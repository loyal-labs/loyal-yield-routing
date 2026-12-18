package agentmcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const (
	MaxOpenDailyCapUSD = 5000
	MinSpendingCapUSD  = 5
	USDCUnitsPerDollar = uint64(1_000_000)
)

// SpendingCapSummary captures live active Policy C1 / C2 state and 24h usage
// for get_permissions, send_or_bridge preview, and /app/agents Spending Limits UI.
type SpendingCapSummary struct {
	OpenCapEnabled           bool                       `json:"openCapEnabled"`
	OpenCapPolicyPDA         string                     `json:"openCapPolicyPda,omitempty"`
	OpenPerTxCapUSD          int                        `json:"openPerTxCapUsd"`
	OpenDailyCapUSD          int                        `json:"openDailyCapUsd"`
	OpenUsed24hUSD           float64                    `json:"openUsed24hUsd"`
	OpenRemaining24hUSD      float64                    `json:"openRemaining24hUsd"`
	TrustedPolicyActive      bool                       `json:"trustedPolicyActive"`
	TrustedPolicyPDA         string                     `json:"trustedPolicyPda,omitempty"`
	TrustedUsed24hUSD        float64                    `json:"trustedUsed24hUsd"`
	TrustedDestinations      []TrustedDestinationRecord `json:"trustedDestinations"`
	InternalPolicyActive     bool                       `json:"internalPolicyActive"`
	EarnMaxVoltrPolicyActive bool                       `json:"earnMaxVoltrPolicyActive"`
}

func intFromConfig(cfg map[string]any, key string) int {
	if cfg == nil {
		return 0
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(math.Round(n))
	default:
		return 0
	}
}

func (s *Service) GetSpendingCapSummary(ctx context.Context, wallet string) SpendingCapSummary {
	now := s.nowUTC()
	out := SpendingCapSummary{
		TrustedDestinations: []TrustedDestinationRecord{},
	}
	policies, _ := s.store.ListSquadsPoliciesByWallet(ctx, wallet)
	for _, p := range policies {
		if p.Status != "active" {
			continue
		}
		if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
			continue
		}
		switch p.PolicyKind {
		case PolicyKindInternalTransfer:
			out.InternalPolicyActive = true
		case PolicyKindEarnMaxVoltr:
			out.EarnMaxVoltrPolicyActive = true
		case PolicyKindOpenSpendingCap:
			if !out.OpenCapEnabled {
				out.OpenCapEnabled = true
				out.OpenCapPolicyPDA = p.PolicyPDA
				out.OpenPerTxCapUSD = intFromConfig(p.Config, "perTxCapUsd")
				out.OpenDailyCapUSD = intFromConfig(p.Config, "dailyCapUsd")
				usedRaw, _ := s.store.SumActiveSpendingUsage24h(ctx, wallet, p.PolicyPDA, now)
				out.OpenUsed24hUSD = math.Round((float64(usedRaw)/1e6)*100) / 100
				rem := float64(out.OpenDailyCapUSD) - out.OpenUsed24hUSD
				if rem < 0 {
					rem = 0
				}
				out.OpenRemaining24hUSD = math.Round(rem*100) / 100
			}
		case PolicyKindTrustedDestinations:
			if !out.TrustedPolicyActive {
				out.TrustedPolicyActive = true
				out.TrustedPolicyPDA = p.PolicyPDA
				usedRaw, _ := s.store.SumActiveSpendingUsage24h(ctx, wallet, p.PolicyPDA, now)
				out.TrustedUsed24hUSD = math.Round((float64(usedRaw)/1e6)*100) / 100
			}
		}
	}
	if dests, err := s.store.ListTrustedDestinationsByWallet(ctx, wallet); err == nil && len(dests) > 0 {
		out.TrustedDestinations = dests
	}
	return out
}

// ---------- Policy C1 (Open Daily Cap) & Policy C2 (Trusted Destinations) Setup ----------
// These methods are called ONLY by authenticated human routes on loyal-web and
// ALWAYS produce a root-wallet-signed Squads transaction. They are NEVER exposed
// as MCP tools.

func (s *Service) PrepareOpenCapPolicySetup(ctx context.Context, wallet, settingsPDA string, enabled bool, perTxUSD, dailyUSD int) (PreparePolicyTxResponse, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		return PreparePolicyTxResponse{}, err
	}
	settings, err := solana.PublicKeyFromBase58(strings.TrimSpace(settingsPDA))
	if err != nil {
		return PreparePolicyTxResponse{}, fmt.Errorf("invalid settings PDA")
	}
	authority, err := solana.PublicKeyFromBase58(strings.TrimSpace(wallet))
	if err != nil {
		return PreparePolicyTxResponse{}, fmt.Errorf("invalid wallet address")
	}

	// Collect any active open_spending_cap policies to remove atomically.
	// Squads ExecuteSettingsTransactionSync requires PolicyCreate BEFORE
	// PolicyRemove so rent refund doesn't precede SystemProgram::CreateAccount
	// CPI (which fails Solana's balance check with UnbalancedInstruction).
	existing, _ := s.store.ListSquadsPoliciesByWallet(ctx, wallet)
	var createActions []squads.EncodedSettingsAction
	var removeActions []squads.EncodedSettingsAction
	var removedPDAs []string
	for _, p := range existing {
		if p.PolicyKind == PolicyKindOpenSpendingCap && p.Status == "active" {
			pk, pErr := solana.PublicKeyFromBase58(p.PolicyPDA)
			if pErr == nil {
				if act, aErr := squads.EncodePolicyRemoveAction(pk); aErr == nil {
					removeActions = append(removeActions, act)
					removedPDAs = append(removedPDAs, p.PolicyPDA)
				}
			}
		}
	}

	now := s.nowUTC()
	var createdPolicies []SquadsPolicyRecord
	var cosignerPubStr string

	if enabled {
		if s.cfg.CoSigner == nil {
			return PreparePolicyTxResponse{}, errors.New("agent co-signer public key is not configured")
		}
		cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		cosignerPubStr = cosignerPub.String()
		if dailyUSD < MinSpendingCapUSD || dailyUSD > MaxOpenDailyCapUSD {
			return PreparePolicyTxResponse{}, fmt.Errorf("daily cap must be between $%d and $%d", MinSpendingCapUSD, MaxOpenDailyCapUSD)
		}
		if perTxUSD < MinSpendingCapUSD || perTxUSD > dailyUSD {
			return PreparePolicyTxResponse{}, fmt.Errorf("per-transfer cap must be between $%d and daily cap ($%d)", MinSpendingCapUSD, dailyUSD)
		}

		seed := s.nextPolicySeed(ctx, wallet, settings)
		expTime := now.Add(MaxGrantLifetime)
		expUnix := expTime.Unix()
		actC1, err := squads.EncodeSpendingLimitPolicyAction(squads.SpendingLimitPolicyParams{
			Settings:           settings,
			PolicySeed:         seed,
			Delegate:           cosignerPub,
			SourceAccountIndex: 0, // Vault 0 (Cash) ONLY
			Mint:               squads.USDCMint,
			StartUnix:          now.Unix(),
			ExpiresUnix:        &expUnix,
			Period:             squads.PeriodDaily,
			MaxPerPeriodRaw:    uint64(dailyUSD) * USDCUnitsPerDollar,
			MaxPerUseRaw:       uint64(perTxUSD) * USDCUnitsPerDollar,
			Destinations:       nil, // empty = Policy C1 open cap to any address
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		createActions = append(createActions, actC1)

		rec, err := s.store.UpsertSquadsPolicy(ctx, SquadsPolicyRecord{
			WalletAddress:  wallet,
			SettingsPDA:    settingsPDA,
			PolicyKind:     PolicyKindOpenSpendingCap,
			PolicyPDA:      actC1.PolicyPDA.String(),
			PolicySeed:     seed,
			CoSignerPubkey: cosignerPubStr,
			KMSKeyAlias:    s.cfg.CoSigner.KeyAlias(),
			Status:         "pending_signature",
			Config: map[string]any{
				"vault":            0,
				"mint":             squads.USDCMint.String(),
				"perTxCapUsd":      perTxUSD,
				"dailyCapUsd":      dailyUSD,
				"replacesPolicies": removedPDAs,
			},
			ExpiresAt: &expTime,
			CreatedAt: now,
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		createdPolicies = append(createdPolicies, rec)
	} else if len(removeActions) == 0 {
		// Nothing active on-chain to remove; return clean empty response
		return PreparePolicyTxResponse{}, nil
	}

	actions := append(createActions, removeActions...)

	rentPayer := s.cfg.FeePayer
	if rentPayer.IsZero() {
		rentPayer = authority
	}
	ix, err := squads.BuildSettingsSyncInstruction(settings, authority, rentPayer, actions)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	wire, err := s.marshalUnsignedSettingsTx(ctx, ix, rentPayer)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	return PreparePolicyTxResponse{
		UnsignedTxBase64:  base64.StdEncoding.EncodeToString(wire),
		Policies:          createdPolicies,
		RevokedPolicyPDAs: removedPDAs,
		CoSignerPubkey:    cosignerPubStr,
	}, nil
}

func (s *Service) PrepareTrustedDestinationsPolicySetup(ctx context.Context, wallet, settingsPDA string) (PreparePolicyTxResponse, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		return PreparePolicyTxResponse{}, err
	}
	settings, err := solana.PublicKeyFromBase58(strings.TrimSpace(settingsPDA))
	if err != nil {
		return PreparePolicyTxResponse{}, fmt.Errorf("invalid settings PDA")
	}
	authority, err := solana.PublicKeyFromBase58(strings.TrimSpace(wallet))
	if err != nil {
		return PreparePolicyTxResponse{}, fmt.Errorf("invalid wallet address")
	}

	dests, err := s.store.ListTrustedDestinationsByWallet(ctx, wallet)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	var pubkeys []solana.PublicKey
	var maxPerTx, maxDaily int
	for _, d := range dests {
		if !strings.EqualFold(d.Network, "solana") {
			continue
		}
		pk, pErr := solana.PublicKeyFromBase58(strings.TrimSpace(d.Address))
		if pErr != nil {
			continue
		}
		pubkeys = append(pubkeys, pk)
		if d.PerTxCapUSD > maxPerTx {
			maxPerTx = d.PerTxCapUSD
		}
		if d.DailyCapUSD > maxDaily {
			maxDaily = d.DailyCapUSD
		}
	}

	// Atomically remove prior active Policy C2 if present (after PolicyCreate
	// so Squads ExecuteSettingsTransactionSync never hits UnbalancedInstruction).
	existing, _ := s.store.ListSquadsPoliciesByWallet(ctx, wallet)
	var createActions []squads.EncodedSettingsAction
	var removeActions []squads.EncodedSettingsAction
	var removedPDAs []string
	for _, p := range existing {
		if p.PolicyKind == PolicyKindTrustedDestinations && p.Status == "active" {
			if pk, pErr := solana.PublicKeyFromBase58(p.PolicyPDA); pErr == nil {
				if act, aErr := squads.EncodePolicyRemoveAction(pk); aErr == nil {
					removeActions = append(removeActions, act)
					removedPDAs = append(removedPDAs, p.PolicyPDA)
				}
			}
		}
	}

	now := s.nowUTC()
	var createdPolicies []SquadsPolicyRecord
	var cosignerPubStr string

	if len(pubkeys) > 0 {
		if s.cfg.CoSigner == nil {
			return PreparePolicyTxResponse{}, errors.New("agent co-signer public key is not configured")
		}
		cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		cosignerPubStr = cosignerPub.String()
		if maxPerTx < MinSpendingCapUSD {
			maxPerTx = 250
		}
		if maxDaily < maxPerTx {
			maxDaily = maxPerTx
		}

		seed := s.nextPolicySeed(ctx, wallet, settings)
		expTime := now.Add(MaxGrantLifetime)
		expUnix := expTime.Unix()
		actC2, err := squads.EncodeSpendingLimitPolicyAction(squads.SpendingLimitPolicyParams{
			Settings:           settings,
			PolicySeed:         seed,
			Delegate:           cosignerPub,
			SourceAccountIndex: 0, // Vault 0 (Cash) ONLY
			Mint:               squads.USDCMint,
			StartUnix:          now.Unix(),
			ExpiresUnix:        &expUnix,
			Period:             squads.PeriodDaily,
			MaxPerPeriodRaw:    uint64(maxDaily) * USDCUnitsPerDollar,
			MaxPerUseRaw:       uint64(maxPerTx) * USDCUnitsPerDollar,
			Destinations:       pubkeys,
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		createActions = append(createActions, actC2)

		destStrings := make([]string, 0, len(pubkeys))
		for _, pk := range pubkeys {
			destStrings = append(destStrings, pk.String())
		}
		rec, err := s.store.UpsertSquadsPolicy(ctx, SquadsPolicyRecord{
			WalletAddress:  wallet,
			SettingsPDA:    settingsPDA,
			PolicyKind:     PolicyKindTrustedDestinations,
			PolicyPDA:      actC2.PolicyPDA.String(),
			PolicySeed:     seed,
			CoSignerPubkey: cosignerPubStr,
			KMSKeyAlias:    s.cfg.CoSigner.KeyAlias(),
			Status:         "pending_signature",
			Config: map[string]any{
				"vault":            0,
				"mint":             squads.USDCMint.String(),
				"perTxCapUsd":      maxPerTx,
				"dailyCapUsd":      maxDaily,
				"destinations":     destStrings,
				"replacesPolicies": removedPDAs,
			},
			ExpiresAt: &expTime,
			CreatedAt: now,
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		createdPolicies = append(createdPolicies, rec)
	} else if len(removeActions) == 0 {
		return PreparePolicyTxResponse{}, nil
	}

	actions := append(createActions, removeActions...)

	rentPayer := s.cfg.FeePayer
	if rentPayer.IsZero() {
		rentPayer = authority
	}
	ix, err := squads.BuildSettingsSyncInstruction(settings, authority, rentPayer, actions)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	wire, err := s.marshalUnsignedSettingsTx(ctx, ix, rentPayer)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	return PreparePolicyTxResponse{
		UnsignedTxBase64:  base64.StdEncoding.EncodeToString(wire),
		Policies:          createdPolicies,
		RevokedPolicyPDAs: removedPDAs,
		CoSignerPubkey:    cosignerPubStr,
	}, nil
}

func (s *Service) marshalUnsignedSettingsTx(ctx context.Context, ix squads.Instruction, rentPayer solana.PublicKey) ([]byte, error) {
	bh := solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi")
	if s.cfg.RPC != nil {
		if liveBH, _, _, bErr := s.cfg.RPC.Blockhash(ctx, rpc.CommitmentConfirmed, 0); bErr == nil {
			bh = liveBH
		}
	}
	tx, err := solana.NewTransaction([]solana.Instruction{toSolanaIx(ix)}, bh, solana.TransactionPayer(rentPayer))
	if err != nil {
		return nil, err
	}
	return tx.MarshalBinary()
}

// ---------- Autonomous SpendingLimit Evaluation & Execution ----------

type spendingPolicyMatch struct {
	Policy      SquadsPolicyRecord
	PerTxCapRaw uint64
	DailyCapRaw uint64
	DestLabel   string
	PolicyKind  string
}

func (s *Service) matchAutonomousSpendingPolicy(ctx context.Context, ac AuthContext, qd sendOrBridgeQuoteData, amountRaw uint64, now time.Time) (*spendingPolicyMatch, string) {
	// Autonomous Squads SpendingLimit covers direct Solana Vault 0 USDC transfers only.
	if qd.Chain != "solana" || qd.Mint != squads.USDCMint.String() {
		return nil, ""
	}
	if !ac.Grant.HasScope(ScopeWithdrawAuto) {
		return nil, "scope_withdraw_auto_not_granted"
	}
	if s.cfg.CoSigner == nil {
		return nil, "cosigner_unavailable"
	}

	policies, err := s.store.ListSquadsPoliciesByWallet(ctx, ac.WalletAddress)
	if err != nil {
		return nil, ""
	}
	var policyC1, policyC2 *SquadsPolicyRecord
	for i := range policies {
		p := &policies[i]
		if p.Status != "active" {
			continue
		}
		if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
			continue
		}
		if p.PolicyKind == PolicyKindTrustedDestinations && policyC2 == nil {
			policyC2 = p
		}
		if p.PolicyKind == PolicyKindOpenSpendingCap && policyC1 == nil {
			policyC1 = p
		}
	}

	// 1. Prefer Policy C2 (Trusted Destinations allowlist) if recipient is saved & active.
	if policyC2 != nil {
		dests, _ := s.store.ListTrustedDestinationsByWallet(ctx, ac.WalletAddress)
		for _, d := range dests {
			if strings.EqualFold(d.Address, qd.Recipient) && strings.EqualFold(d.Network, "solana") && d.Status == "active" {
				perTx := uint64(d.PerTxCapUSD) * USDCUnitsPerDollar
				daily := uint64(d.DailyCapUSD) * USDCUnitsPerDollar
				if pPerTx := uint64(intFromConfig(policyC2.Config, "perTxCapUsd")) * USDCUnitsPerDollar; pPerTx > 0 && pPerTx < perTx {
					perTx = pPerTx
				}
				if pDaily := uint64(intFromConfig(policyC2.Config, "dailyCapUsd")) * USDCUnitsPerDollar; pDaily > 0 && pDaily < daily {
					daily = pDaily
				}
				if amountRaw <= perTx && amountRaw <= daily {
					return &spendingPolicyMatch{
						Policy:      *policyC2,
						PerTxCapRaw: perTx,
						DailyCapRaw: daily,
						DestLabel:   d.Label,
						PolicyKind:  PolicyKindTrustedDestinations,
					}, ""
				}
				return nil, "trusted_destination_cap_exceeded"
			}
		}
	}

	// 2. Otherwise check Policy C1 (Open daily spending cap).
	if policyC1 != nil {
		perTx := uint64(intFromConfig(policyC1.Config, "perTxCapUsd")) * USDCUnitsPerDollar
		daily := uint64(intFromConfig(policyC1.Config, "dailyCapUsd")) * USDCUnitsPerDollar
		if perTx > 0 && daily > 0 && amountRaw <= perTx && amountRaw <= daily {
			return &spendingPolicyMatch{
				Policy:      *policyC1,
				PerTxCapRaw: perTx,
				DailyCapRaw: daily,
				DestLabel:   qd.RecipientLabel,
				PolicyKind:  PolicyKindOpenSpendingCap,
			}, ""
		}
		if perTx > 0 && amountRaw > perTx {
			return nil, "per_tx_spending_cap_exceeded"
		}
		return nil, "daily_spending_cap_exceeded"
	}

	return nil, "no_active_spending_policy"
}

// tryAutonomousSpendingLimitSend attempts to execute a Solana USDC send
// autonomously via Squads SpendingLimit Policy C1 or C2. It returns handled=true
// when the send completed (or is replaying an existing reservation), or
// handled=false + fallbackReason when execution should seamlessly fall through
// to the M2 human Approval Screen.
func (s *Service) tryAutonomousSpendingLimitSend(
	ctx context.Context,
	ac AuthContext,
	qd sendOrBridgeQuoteData,
	idemp string,
	now time.Time,
) (resp any, summary string, handled bool, fallbackReason string, err error) {
	// Replay check first — guarantees deterministic idempotency even if cap is now full.
	if existing, lookupErr := s.store.GetSpendingReservationByIdempotency(ctx, ac.Grant.ID, idemp); lookupErr == nil {
		r, sum := s.formatSpendingReservationResponse(ctx, existing)
		return r, sum, true, "", nil
	}

	var amountRaw uint64
	if _, scanErr := fmt.Sscanf(qd.AmountRaw, "%d", &amountRaw); scanErr != nil || amountRaw == 0 {
		return nil, "", false, "", nil
	}

	match, reason := s.matchAutonomousSpendingPolicy(ctx, ac, qd, amountRaw, now)
	if match == nil {
		return nil, "", false, reason, nil
	}

	// Atomically reserve daily budget BEFORE co-signing or broadcasting.
	res, created, rErr := s.store.ReserveSpendingBudget(ctx, SpendingReservationRecord{
		ID:             uuid.NewString(),
		GrantID:        ac.Grant.ID,
		WalletAddress:  ac.WalletAddress,
		PolicyPDA:      match.Policy.PolicyPDA,
		PolicyKind:     match.PolicyKind,
		IdempotencyKey: idemp,
		Destination:    qd.Recipient,
		Chain:          qd.Chain,
		AmountRaw:      amountRaw,
		CreatedAt:      now,
	}, match.DailyCapRaw, now)
	if rErr != nil {
		if errors.Is(rErr, ErrSpendingCapExhausted) {
			s.metrics.IncSpendingCapExhausted(match.PolicyKind)
			return nil, "", false, "daily_spending_cap_exhausted", nil
		}
		return nil, "", false, "", rErr
	}
	if !created {
		r, sum := s.formatSpendingReservationResponse(ctx, res)
		return r, sum, true, "", nil
	}

	// Build Squads ExecuteSpendingLimit transaction for Vault 0 USDC
	settings, v0, _, _, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}
	policyPDA, err := solana.PublicKeyFromBase58(match.Policy.PolicyPDA)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}
	destOwner, err := solana.PublicKeyFromBase58(qd.Recipient)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}
	cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}
	v0USDC, err := txguard.DeriveATA(v0, squads.USDCMint, txguard.SPLTokenProgramID)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}
	dstATA, err := txguard.DeriveATA(destOwner, squads.USDCMint, txguard.SPLTokenProgramID)
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}

	feePayer := s.cfg.FeePayer
	if feePayer.IsZero() {
		feePayer = cosignerPub
	}
	createDstATA := txguard.BuildCreateATAIdempotentInstruction(feePayer, dstATA, destOwner, squads.USDCMint, txguard.SPLTokenProgramID)
	spendIx, err := squads.ExecuteSpendingLimit(squads.ExecuteSpendingLimitParams{
		Policy:         policyPDA,
		Signer:         cosignerPub,
		Settings:       settings,
		AccountIndex:   0,
		Mint:           squads.USDCMint,
		SourceATA:      v0USDC,
		DestinationATA: dstATA,
		Destination:    destOwner,
		TokenProgram:   txguard.SPLTokenProgramID,
		Decimals:       6,
		AmountRaw:      amountRaw,
	})
	if err != nil {
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "released", nil, now)
		return nil, "", true, "", err
	}

	sigStr, bErr := s.cosignAndBroadcastSpending(ctx, []squads.Instruction{createDstATA, spendIx}, feePayer)
	if bErr != nil {
		// On uncertain finality (timeout / ambiguous network failure), KEEP the
		// budget reservation held in status='uncertain' so concurrent retries
		// cannot double-spend past the daily cap!
		if errors.Is(bErr, context.DeadlineExceeded) || errors.Is(bErr, ErrBroadcastUncertain) {
			res, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "uncertain", nil, s.nowUTC())
			s.metrics.IncAutonomousSend(match.PolicyKind, "uncertain")
			gid := ac.Grant.ID
			_ = s.store.AppendAuditEvent(ctx, AuditEvent{
				GrantID:       &gid,
				WalletAddress: ac.WalletAddress,
				Assistant:     ac.Grant.Assistant,
				EventKind:     "autonomous_send",
				ToolName:      "send_or_bridge",
				Outcome:       "uncertain",
				Detail: map[string]any{
					"reservation_id": res.ID,
					"policy_kind":    match.PolicyKind,
					"recipient":      qd.Recipient,
					"amount_usdc":    qd.AmountFormatted,
					"error":          bErr.Error(),
				},
			})
			r, sum := s.formatSpendingReservationResponse(ctx, res)
			return r, sum, true, "", nil
		}
		// Definitive preflight/signing error before broadcast: release budget cleanly.
		_, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "failed", nil, s.nowUTC())
		s.metrics.IncAutonomousSend(match.PolicyKind, "error")
		return nil, "", true, "", fmt.Errorf("autonomous spending limit send failed: %w", bErr)
	}

	res, _ = s.store.UpdateSpendingReservationStatus(ctx, res.ID, "confirmed", &sigStr, s.nowUTC())
	s.metrics.IncAutonomousSend(match.PolicyKind, "ok")

	gid := ac.Grant.ID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: ac.WalletAddress,
		Assistant:     ac.Grant.Assistant,
		EventKind:     "autonomous_send",
		ToolName:      "send_or_bridge",
		Outcome:       "ok",
		Detail: map[string]any{
			"reservation_id": res.ID,
			"policy_kind":    match.PolicyKind,
			"recipient":      qd.Recipient,
			"amount_usdc":    qd.AmountFormatted,
			"tx_signature":   sigStr,
		},
	})
	if s.cfg.Alerts != nil {
		label := qd.Recipient
		if match.DestLabel != "" {
			label = match.DestLabel
		}
		_ = s.cfg.Alerts.SendActionReceipt(ctx, AlertPayload{
			WalletAddress:   ac.WalletAddress,
			IntentID:        res.ID,
			IdempotencyName: "agent-autonomous-send:" + res.ID,
			Title:           fmt.Sprintf("%s sent %s USDC", ac.Grant.Name, qd.AmountFormatted),
			Body:            fmt.Sprintf("Autonomous Cash (Vault 0) send to %s within your Spending Limit. Open Loyal to review or pause agents.", label),
			Route:           "/app/agents?view=limits",
			DeepLinkURL:     s.appOrigin() + "/app/agents?view=limits",
		})
	}

	r, sum := s.formatSpendingReservationResponse(ctx, res)
	return r, sum, true, "", nil
}

func (s *Service) cosignAndBroadcastSpending(ctx context.Context, ixs []squads.Instruction, feePayer solana.PublicKey) (string, error) {
	bh := solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi")
	if s.cfg.RPC != nil {
		if liveBH, _, _, err := s.cfg.RPC.Blockhash(ctx, rpc.CommitmentConfirmed, 0); err == nil {
			bh = liveBH
		}
	}
	solIxs := make([]solana.Instruction, 0, len(ixs))
	for _, ix := range ixs {
		solIxs = append(solIxs, toSolanaIx(ix))
	}
	tx, err := solana.NewTransaction(solIxs, bh, solana.TransactionPayer(feePayer))
	if err != nil {
		return "", err
	}
	start := time.Now()
	signErr := s.cfg.CoSigner.SignTransaction(ctx, tx)
	s.metrics.ObserveKMSSign("spending_limit", time.Since(start), signErr)
	if signErr != nil {
		return "", signErr
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		return "", err
	}
	if s.cfg.Broadcaster != nil {
		sig, err := s.cfg.Broadcaster.SendSignedTransaction(ctx, wire)
		if err != nil {
			return "", err
		}
		return sig.String(), nil
	}
	if len(tx.Signatures) > 0 {
		return tx.Signatures[0].String(), nil
	}
	return "", errors.New("signed transaction missing signature")
}

func (s *Service) formatSpendingReservationResponse(ctx context.Context, res SpendingReservationRecord) (any, string) {
	status := res.Status
	if status == "confirmed" {
		status = "completed"
	}
	usedRaw, _ := s.store.SumActiveSpendingUsage24h(ctx, res.WalletAddress, res.PolicyPDA, s.nowUTC())
	resp := map[string]any{
		"request_id":     res.ID,
		"kind":           "withdraw",
		"autonomous":     true,
		"policy_kind":    res.PolicyKind,
		"policy_pda":     res.PolicyPDA,
		"chain":          res.Chain,
		"asset":          "USDC",
		"amount":         txguard.FormatRawAmount(res.AmountRaw, 6),
		"recipient":      res.Destination,
		"status":         status,
		"daily_used_usd": math.Round((float64(usedRaw)/1e6)*100) / 100,
	}
	if res.TxSignature != nil {
		resp["tx_signature"] = *res.TxSignature
	}
	summary := fmt.Sprintf("Autonomous Cash send %s (%s USDC to %s via %s) status: %s.",
		res.ID, txguard.FormatRawAmount(res.AmountRaw, 6), res.Destination, res.PolicyKind, status)
	return resp, summary
}
