package squads

import (
	"testing"

	"github.com/solana-foundation/solana-go/v2"
)

func TestAgentPolicyABundleDecodesCleanlyWithZeroKamino(t *testing.T) {
	settings := solana.NewWallet().PublicKey()
	authority := solana.NewWallet().PublicKey()
	cosigner := solana.NewWallet().PublicKey()
	vault2, _, _ := SmartAccountAddress(settings, 2)
	v2USDC := solana.NewWallet().PublicKey()
	v2LP := solana.NewWallet().PublicKey()
	v2Escrow := solana.NewWallet().PublicKey()
	v2Receipt := solana.NewWallet().PublicKey()
	exp := int64(1800000000)

	actA, err := EncodeInternalFundTransferPolicyAction(InternalTransferPolicyParams{
		Settings:    settings,
		PolicySeed:  101,
		Delegate:    cosigner,
		ExpiresUnix: &exp,
	})
	if err != nil {
		t.Fatalf("Policy A encode: %v", err)
	}
	actB, err := EncodeEarnMaxVoltrPolicyAction(EarnMaxVoltrPolicyParams{
		Settings:       settings,
		PolicySeed:     102,
		Delegate:       cosigner,
		Vault2:         vault2,
		Vault2USDCATA:  v2USDC,
		Vault2LPATA:    v2LP,
		Vault2EscrowLP: v2Escrow,
		Vault2Receipt:  v2Receipt,
		ExpiresUnix:    &exp,
	})
	if err != nil {
		t.Fatalf("Policy B encode: %v", err)
	}

	ix, err := BuildSettingsSyncInstruction(settings, authority, authority, []EncodedSettingsAction{actA, actB})
	if err != nil {
		t.Fatalf("batch settings sync: %v", err)
	}
	if ix.ProgramID != ProgramID || len(ix.Accounts) != 7 {
		t.Fatalf("unexpected batched policy ix accounts: len=%d", len(ix.Accounts))
	}

	// DecodeSettingsActions parses Policy B (ProgramInteraction) cleanly and skips Policy A (InternalFundTransfer)
	decoded, err := DecodeSettingsActions(ix)
	if err != nil {
		t.Fatalf("DecodeSettingsActions failed on Policy A + Policy B bundle: %v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("expected 1 ProgramInteraction action (Policy B), got %d", len(decoded))
	}
	b := decoded[0]
	if b.PolicySeed != 102 || b.Payload.VaultIndex != 2 || len(b.Payload.Constraints) != 3 {
		t.Fatalf("unexpected Policy B decoded payload: %+v", b)
	}
	for i, c := range b.Payload.Constraints {
		if c.ProgramID != VoltrProgramID {
			t.Fatalf("constraint %d program=%s, want Voltr only (zero Kamino)", i, c.ProgramID)
		}
	}
	if !CreationTableIsTight(b.Payload) {
		t.Fatal("expected Policy B pubkey table to be tight (no unused keys)")
	}
	if len(actB.Bytes) < 10 || actB.Bytes[9] != policyCreationLegacyProgramInteraction {
		t.Fatalf("Policy B must use mainnet LegacyProgramInteraction tag %d, got %d", policyCreationLegacyProgramInteraction, actB.Bytes[9])
	}
	metas := make(solana.AccountMetaSlice, len(ix.Accounts))
	for i := range ix.Accounts {
		a := ix.Accounts[i]
		metas[i] = &a
	}
	solIx := solana.NewInstruction(ix.ProgramID, metas, ix.Data)
	tx, err := solana.NewTransaction([]solana.Instruction{solIx}, solana.Hash{}, solana.TransactionPayer(authority))
	if err != nil {
		t.Fatalf("build Policy A+B tx: %v", err)
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal Policy A+B tx: %v", err)
	}
	if len(wire) > 1130 {
		t.Fatalf("Policy A+B tx wire size = %d bytes (>1130 leaves insufficient headroom for wallet ComputeBudget instructions)", len(wire))
	}

	// Verify Policy C1 (open cap), Policy C2 (trusted), PolicyRemove, and Execute builders
	c1, err := EncodeSpendingLimitPolicyAction(SpendingLimitPolicyParams{
		Settings:        settings,
		PolicySeed:      103,
		Delegate:        cosigner,
		Period:          PeriodDaily,
		MaxPerPeriodRaw: 100_000_000,
		MaxPerUseRaw:    50_000_000,
	})
	if err != nil {
		t.Fatalf("Policy C1 encode: %v", err)
	}
	rem, err := EncodePolicyRemoveAction(c1.PolicyPDA)
	if err != nil {
		t.Fatalf("PolicyRemove encode: %v", err)
	}
	remIx, err := BuildSettingsSyncInstruction(settings, authority, authority, []EncodedSettingsAction{rem})
	if err != nil || len(remIx.Accounts) != 6 {
		t.Fatalf("PolicyRemove build failed: %v", err)
	}
	execIFT, err := ExecuteInternalFundTransfer(ExecuteInternalTransferParams{
		Policy:           actA.PolicyPDA,
		Signer:           cosigner,
		Settings:         settings,
		SourceIndex:      0,
		DestinationIndex: 2,
		SourceATA:        solana.NewWallet().PublicKey(),
		DestinationATA:   v2USDC,
		Decimals:         6,
		AmountRaw:        250_000_000,
	})
	if err != nil || execIFT.ProgramID != ProgramID || len(execIFT.Accounts) != 8 {
		t.Fatalf("ExecuteInternalFundTransfer failed: %v", err)
	}
}
