package txguard

import (
	"encoding/binary"
	"fmt"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const MaxVault0InnerInstructions = 20

type RejectionError struct {
	Code    string
	Message string
}

func (e *RejectionError) Error() string {
	return e.Code + ": " + e.Message
}

type FilterContext struct {
	SettingsPDA        solana.PublicKey
	Vault0             solana.PublicKey
	Vault1             solana.PublicKey
	Vault2             solana.PublicKey
	ProtectedAccounts  []solana.PublicKey // extra Vault 1/2 ATAs, obligations, policies
	AllowedExtraSigner solana.PublicKey   // optional sponsor/feePayer
}

type FilterResult struct {
	Programs            []ProgramVerdict
	AllProgramsVerified bool
}

func DeriveATA(owner, mint, tokenProgram solana.PublicKey) (solana.PublicKey, error) {
	if tokenProgram.IsZero() {
		tokenProgram = SPLTokenProgramID
	}
	ata, _, err := solana.FindProgramAddress(
		[][]byte{owner[:], tokenProgram[:], mint[:]},
		AssociatedTokenProgramID,
	)
	return ata, err
}

func buildProtectedSet(fc FilterContext) map[solana.PublicKey]string {
	protected := map[solana.PublicKey]string{}
	add := func(pk solana.PublicKey, label string) {
		if !pk.IsZero() {
			protected[pk] = label
		}
	}
	add(fc.Vault1, "Vault 1 (Earn)")
	add(fc.Vault2, "Vault 2 (Earn MAX)")
	for _, extra := range fc.ProtectedAccounts {
		add(extra, "protected yield account")
	}

	// Derive ATAs for all curated tokens on Vault 1 and Vault 2 so even
	// pre-computed/unfunded ATAs belonging to Earn or Earn MAX can never be touched.
	for _, vault := range []struct {
		pk    solana.PublicKey
		label string
	}{
		{fc.Vault1, "Vault 1 (Earn) token account"},
		{fc.Vault2, "Vault 2 (Earn MAX) token account"},
	} {
		if vault.pk.IsZero() {
			continue
		}
		for _, tok := range curatedTokens {
			if ata, err := DeriveATA(vault.pk, tok.Mint, tok.TokenProgram); err == nil {
				add(ata, vault.label)
			}
			if tok.TokenProgram != SPLTokenProgramID {
				if ata, err := DeriveATA(vault.pk, tok.Mint, SPLTokenProgramID); err == nil {
					add(ata, vault.label)
				}
			}
		}
	}
	return protected
}

// ValidateVault0Instructions applies Loyal's hard instruction filter before an
// agent-proposed transaction can ever become a user Approval Intent.
func ValidateVault0Instructions(fc FilterContext, inner []squads.Instruction) (FilterResult, error) {
	if len(inner) == 0 {
		return FilterResult{}, &RejectionError{
			Code:    "empty_instructions",
			Message: "at least one inner instruction is required",
		}
	}
	if len(inner) > MaxVault0InnerInstructions {
		return FilterResult{}, &RejectionError{
			Code:    "too_many_instructions",
			Message: fmt.Sprintf("at most %d inner instructions allowed (got %d)", MaxVault0InnerInstructions, len(inner)),
		}
	}

	protected := buildProtectedSet(fc)
	seenPrograms := map[solana.PublicKey]bool{}
	var verdicts []ProgramVerdict
	allVerified := true

	for idx, ix := range inner {
		// Rule 1: Block any Squads Smart Account program call (prevents settings/policy smuggling)
		if ix.ProgramID == squads.ProgramID {
			return FilterResult{}, &RejectionError{
				Code:    "blocked_squads_program",
				Message: fmt.Sprintf("instruction %d invokes Squads Smart Account program directly", idx),
			}
		}

		// Inspect every account meta
		for aIdx, meta := range ix.Accounts {
			// Block referencing Settings PDA anywhere as writable (or at all in Squads context)
			if !fc.SettingsPDA.IsZero() && meta.PublicKey == fc.SettingsPDA && meta.IsWritable {
				return FilterResult{}, &RejectionError{
					Code:    "blocked_settings_pda",
					Message: fmt.Sprintf("instruction %d attempts writable access to smart account settings PDA", idx),
				}
			}
			// Rule 2: Block any account touching Vault 1 or Vault 2 (or their ATAs/obligations)
			if label, hit := protected[meta.PublicKey]; hit {
				return FilterResult{}, &RejectionError{
					Code:    "blocked_protected_vault",
					Message: fmt.Sprintf("instruction %d account %d touches %s; agent actions are isolated to Vault 0 (Cash)", idx, aIdx, label),
				}
			}
			// Rule 3: Block foreign signers in inner instructions
			if meta.IsSigner && meta.PublicKey != fc.Vault0 && (fc.AllowedExtraSigner.IsZero() || meta.PublicKey != fc.AllowedExtraSigner) {
				return FilterResult{}, &RejectionError{
					Code:    "blocked_foreign_signer",
					Message: fmt.Sprintf("instruction %d requires unexpected signer %s", idx, meta.PublicKey.String()),
				}
			}
		}

		// Rule 4: Block dangerous SPL Token & Token-2022 instructions
		if ix.ProgramID == SPLTokenProgramID || ix.ProgramID == SPLToken2022ProgramID {
			if err := validateSPLTokenInstruction(idx, fc.Vault0, ix); err != nil {
				return FilterResult{}, err
			}
		}

		// Rule 5: Block dangerous System Program instructions (Assign, Nonce authority, etc.)
		if ix.ProgramID == SystemProgramID {
			if err := validateSystemInstruction(idx, ix); err != nil {
				return FilterResult{}, err
			}
		}

		if !seenPrograms[ix.ProgramID] {
			seenPrograms[ix.ProgramID] = true
			v := ClassifyProgram(ix.ProgramID)
			if !v.Verified {
				allVerified = false
			}
			verdicts = append(verdicts, v)
		}
	}

	return FilterResult{
		Programs:            verdicts,
		AllProgramsVerified: allVerified,
	}, nil
}

func validateSPLTokenInstruction(idx int, vault0 solana.PublicKey, ix squads.Instruction) error {
	if len(ix.Data) == 0 {
		return &RejectionError{
			Code:    "invalid_spl_instruction",
			Message: fmt.Sprintf("instruction %d has empty SPL token data", idx),
		}
	}
	op := ix.Data[0]
	switch op {
	case 6: // SetAuthority
		return &RejectionError{
			Code:    "blocked_spl_set_authority",
			Message: fmt.Sprintf("instruction %d invokes SPL SetAuthority, which is forbidden", idx),
		}
	case 4, 13: // Approve, ApproveChecked
		return &RejectionError{
			Code:    "blocked_spl_approve",
			Message: fmt.Sprintf("instruction %d invokes SPL Approve/ApproveChecked; delegated token allowances are forbidden", idx),
		}
	case 9: // CloseAccount: accounts are [account, destination, owner]
		if len(ix.Accounts) >= 2 && !vault0.IsZero() && ix.Accounts[1].PublicKey != vault0 {
			return &RejectionError{
				Code:    "blocked_spl_close_account",
				Message: fmt.Sprintf("instruction %d closes a token account to a destination other than Vault 0", idx),
			}
		}
	}
	return nil
}

func validateSystemInstruction(idx int, ix squads.Instruction) error {
	if len(ix.Data) < 4 {
		return &RejectionError{
			Code:    "invalid_system_instruction",
			Message: fmt.Sprintf("instruction %d has truncated System Program data", idx),
		}
	}
	disc := binary.LittleEndian.Uint32(ix.Data[:4])
	switch disc {
	case 1: // Assign
		return &RejectionError{
			Code:    "blocked_system_assign",
			Message: fmt.Sprintf("instruction %d invokes SystemProgram.Assign, which is forbidden", idx),
		}
	case 10: // AssignWithSeed
		return &RejectionError{
			Code:    "blocked_system_assign",
			Message: fmt.Sprintf("instruction %d invokes SystemProgram.AssignWithSeed, which is forbidden", idx),
		}
	case 4, 5, 6, 7: // Nonce account mutations / AuthorizeNonceAccount
		return &RejectionError{
			Code:    "blocked_system_nonce",
			Message: fmt.Sprintf("instruction %d modifies a durable nonce account, which is forbidden", idx),
		}
	}
	return nil
}
