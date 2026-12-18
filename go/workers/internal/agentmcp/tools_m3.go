package agentmcp

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/voltr"
)

// EarnMaxMovePreview carries certified Earn MAX pricing + break-even analysis
// so the assistant can decide whether an entry fee is worth paying.
type EarnMaxMovePreview struct {
	EntryFeeBps           int
	EntryFeeUSD           float64
	SourceAPYPct          float64
	TargetAPYPct          float64
	BreakEvenDays         int
	WaitingNAVPublication bool
	LiquidityNote         string
	Warnings              []string
}

type EarnMaxMoveQuoter interface {
	PreviewDeposit(ctx context.Context, vault2 solana.PublicKey, fromVault int, amountRaw uint64) (EarnMaxMovePreview, error)
}

// Vault1HandoffCoordinator bridges Vault 1 (Earn) two-transaction flows without
// granting any Kamino policy to the AI agent co-signer.
type Vault1HandoffCoordinator interface {
	HasEarnRoutePolicy(ctx context.Context, wallet, settingsPDA string) (bool, error)
	NotifyIdleDeposit(ctx context.Context, wallet, settingsPDA string, amountRaw uint64, transferTxSig string) error
	RequestEarnUnwind(ctx context.Context, res VaultExitReservation) error
}

// TxBroadcaster submits co-signed Solana transactions to the cluster.
type TxBroadcaster interface {
	SendSignedTransaction(ctx context.Context, wire []byte) (solana.Signature, error)
}

func parseVaultName(raw string) (int, string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cash", "vault0", "0":
		return 0, "Cash (Vault 0)", nil
	case "earn", "vault1", "1":
		return 1, "Earn (Vault 1)", nil
	case "earn_max", "earn-max", "earnmax", "vault2", "2":
		return 2, "Earn MAX (Vault 2)", nil
	default:
		return -1, "", fmt.Errorf("unknown account %q (want cash, earn, or earn_max)", raw)
	}
}

func computeBreakEvenDays(feeBps int, sourceAPY, targetAPY float64) int {
	if feeBps <= 0 {
		return 0
	}
	spreadPct := targetAPY - sourceAPY
	if spreadPct <= 0.01 {
		return 9999
	}
	// feePct / (spreadPct / 365)
	feePct := float64(feeBps) / 100.0
	days := math.Ceil((feePct / spreadPct) * 365.0)
	if days < 1 {
		return 1
	}
	return int(days)
}

type moveInternalArgs struct {
	Mode           string `json:"mode"`                      // preview | execute
	Action         string `json:"action,omitempty"`          // move (default) | claim_earn_max
	FromAccount    string `json:"from_account,omitempty"`    // cash | earn | earn_max
	ToAccount      string `json:"to_account,omitempty"`      // cash | earn | earn_max
	Amount         string `json:"amount,omitempty"`          // USDC decimal amount
	IdempotencyKey string `json:"idempotency_key,omitempty"` // required for execute
}

type feeGuardDecision struct {
	Allowed       bool
	Code          string
	Reason        string
	DailyUsedUSD  float64
	DailyCapUSD   float64
	CooldownUntil *time.Time
}

func (s *Service) evaluateFeeGuard(
	ctx context.Context,
	g Grant,
	fromVault, toVault int,
	amountRaw uint64,
	entryFeeBps int,
	now time.Time,
) feeGuardDecision {
	gr := g.Guardrails
	if gr.MaxEntryFeeBps <= 0 {
		gr.MaxEntryFeeBps = DefaultGuardrails().MaxEntryFeeBps
	}
	if gr.ReversalCooldownSec <= 0 {
		gr.ReversalCooldownSec = DefaultGuardrails().ReversalCooldownSec
	}
	if gr.DailyInternalCapUSD <= 0 {
		gr.DailyInternalCapUSD = DefaultGuardrails().DailyInternalCapUSD
	}

	// 1. Entry-fee bps cap (protects against moving into Earn MAX when entry fee spikes)
	if entryFeeBps > gr.MaxEntryFeeBps {
		return feeGuardDecision{
			Allowed:     false,
			Code:        "fee_bps_exceeded",
			Reason:      fmt.Sprintf("Earn MAX entry fee is %d bps (%.2f%%), exceeding your %d bps guardrail cap.", entryFeeBps, float64(entryFeeBps)/100.0, gr.MaxEntryFeeBps),
			DailyCapUSD: float64(gr.DailyInternalCapUSD),
		}
	}

	window := max(24*time.Hour, time.Duration(gr.ReversalCooldownSec)*time.Second)
	recent, _ := s.store.ListRecentInternalMovesByWallet(ctx, g.WalletAddress, now.Add(-window))

	var dailyRaw uint64
	dayCutoff := now.Add(-24 * time.Hour)
	cooldownCutoff := now.Add(-time.Duration(gr.ReversalCooldownSec) * time.Second)

	for _, mv := range recent {
		if mv.Status == "refused" || mv.Status == "failed" {
			continue
		}
		// 2. Reversal cooldown check (prevents back-and-forth churn)
		if mv.Action == "move" && mv.FromVault == toVault && mv.ToVault == fromVault && mv.CreatedAt.After(cooldownCutoff) {
			until := mv.CreatedAt.Add(time.Duration(gr.ReversalCooldownSec) * time.Second)
			return feeGuardDecision{
				Allowed:       false,
				Code:          "reversal_cooldown_active",
				Reason:        fmt.Sprintf("Reversal cooldown active after moving Vault %d -> Vault %d at %s; wait until %s.", mv.FromVault, mv.ToVault, mv.CreatedAt.UTC().Format("15:04 UTC"), until.UTC().Format("15:04 UTC")),
				DailyCapUSD:   float64(gr.DailyInternalCapUSD),
				CooldownUntil: &until,
			}
		}
		if !mv.CreatedAt.Before(dayCutoff) {
			dailyRaw += mv.AmountRaw
		}
	}

	// 3. Rolling 24h daily internal volume cap
	usedUSD := float64(dailyRaw) / 1e6
	proposedUSD := float64(amountRaw) / 1e6
	if usedUSD+proposedUSD > float64(gr.DailyInternalCapUSD)+1e-6 {
		return feeGuardDecision{
			Allowed:      false,
			Code:         "daily_internal_cap_exceeded",
			Reason:       fmt.Sprintf("Moving $%.2f would exceed your $%d daily internal rebalance cap ($%.2f already moved in the last 24h).", proposedUSD, gr.DailyInternalCapUSD, usedUSD),
			DailyUsedUSD: usedUSD,
			DailyCapUSD:  float64(gr.DailyInternalCapUSD),
		}
	}

	return feeGuardDecision{
		Allowed:      true,
		DailyUsedUSD: usedUSD,
		DailyCapUSD:  float64(gr.DailyInternalCapUSD),
	}
}

func (s *Service) handleToolMoveInternal(ctx context.Context, ac AuthContext, rawArgs json.RawMessage) (any, string, error) {
	var args moveInternalArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, "", fmt.Errorf("invalid move_internal arguments: %w", err)
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "preview"
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		action = "move"
	}
	if action != "move" && action != "claim_earn_max" {
		return nil, "", fmt.Errorf("action must be move or claim_earn_max")
	}

	if action == "claim_earn_max" {
		return s.handleClaimEarnMax(ctx, ac, mode, args)
	}

	fromIdx, fromLabel, err := parseVaultName(args.FromAccount)
	if err != nil {
		return nil, "", fmt.Errorf("from_account: %w", err)
	}
	toIdx, toLabel, err := parseVaultName(args.ToAccount)
	if err != nil {
		return nil, "", fmt.Errorf("to_account: %w", err)
	}
	if fromIdx == toIdx {
		return nil, "", fmt.Errorf("from_account and to_account must differ")
	}
	amountRaw, err := txguard.ParseDecimalToRaw(args.Amount, 6)
	if err != nil {
		return nil, "", err
	}

	settings, v0, v1, v2, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		return nil, "", err
	}
	_ = v0

	// Check Earn MAX entry fee & break-even when destination is Earn MAX (Vault 2)
	var emPrev EarnMaxMovePreview
	var warnings []string
	if toIdx == 2 {
		if s.cfg.EarnMaxQuoter != nil {
			emPrev, err = s.cfg.EarnMaxQuoter.PreviewDeposit(ctx, v2, fromIdx, amountRaw)
			if err != nil {
				return nil, "", fmt.Errorf("earn max deposit preview: %w", err)
			}
			warnings = append(warnings, emPrev.Warnings...)
			if emPrev.WaitingNAVPublication {
				warnings = append(warnings, "Earn MAX NAV publication is pending; deposit execution must wait until the next certified NAV lands.")
			}
		} else {
			// Default conservative estimate when quoter not attached
			emPrev = EarnMaxMovePreview{
				EntryFeeBps:   15,
				EntryFeeUSD:   (float64(amountRaw) / 1e6) * 0.0015,
				SourceAPYPct:  4.5,
				TargetAPYPct:  11.5,
				BreakEvenDays: computeBreakEvenDays(15, 4.5, 11.5),
				LiquidityNote: "Earn MAX withdrawals queue for redemption before claiming back to Cash.",
			}
		}
		if emPrev.EntryFeeBps > 0 {
			warnings = append(warnings, fmt.Sprintf("%.2f%% Earn MAX entry fee (~$%.2f), ~%d days to break even vs %s.", float64(emPrev.EntryFeeBps)/100.0, emPrev.EntryFeeUSD, emPrev.BreakEvenDays, fromLabel))
		}
	}

	// Check Vault 1 Earn RoutePolicy readiness when touching Earn (Vault 1)
	needsEarnOnboarding := false
	if (fromIdx == 1 || toIdx == 1) && s.cfg.Vault1Handoff != nil {
		ready, hErr := s.cfg.Vault1Handoff.HasEarnRoutePolicy(ctx, ac.WalletAddress, ac.SettingsPDA)
		if hErr == nil && !ready {
			needsEarnOnboarding = true
			warnings = append(warnings, fmt.Sprintf("Earn (Vault 1) RoutePolicy is not active yet. Open %s/app/earn to enable Earn first.", s.appOrigin()))
		}
	}

	// Check on-chain Policy A & Policy B status
	policies, _ := s.store.ListSquadsPoliciesByWallet(ctx, ac.WalletAddress)
	var policyA, policyB *SquadsPolicyRecord
	for i := range policies {
		if policies[i].Status != "active" {
			continue
		}
		if policies[i].PolicyKind == PolicyKindInternalTransfer {
			policyA = &policies[i]
		}
		if policies[i].PolicyKind == PolicyKindEarnMaxVoltr {
			policyB = &policies[i]
		}
	}
	needsPolicySetup := policyA == nil || (toIdx == 2 && policyB == nil) || (fromIdx == 2 && policyB == nil)
	if needsPolicySetup {
		warnings = append(warnings, fmt.Sprintf("Internal Moves Smart Account policy is not enabled yet. Enable it with 1 signature at %s/app/agents.", s.appOrigin()))
	}

	// Check source vault live balance & Earn deployed-vs-idle availability
	var (
		balanceKnown            bool
		sourceAvailableUSDC     float64
		sourceIdleUSDC          float64
		sourceDeployedUSDC      float64
		sufficientBalance       = true
		requiresEarnUnwindInApp bool
	)
	if s.portfolio != nil {
		liveReader, isLive := s.portfolio.(*LivePortfolioReader)
		hasLiveSources := !isLive || liveReader.Chain != nil || liveReader.YieldDB != nil || liveReader.EarnMax != nil
		if hasLiveSources {
			if overview, ovErr := s.portfolio.AccountOverview(ctx, ac.WalletAddress, ac.SettingsPDA); ovErr == nil {
				for _, v := range overview.Vaults {
					if v.VaultIndex != fromIdx {
						continue
					}
					if v.Status == "unavailable" {
						break
					}
					balanceKnown = true
					sourceAvailableUSDC = v.UsdcBalance
					if v.IdleUsdc != nil {
						sourceIdleUSDC = *v.IdleUsdc
					}
					if v.DeployedUsdc != nil {
						sourceDeployedUSDC = *v.DeployedUsdc
					}
					requestedUSDC := float64(amountRaw) / 1e6
					if requestedUSDC > sourceAvailableUSDC+0.005 {
						sufficientBalance = false
						warnings = append(warnings, fmt.Sprintf("Insufficient balance in %s: requested $%.2f but available balance is $%.2f.", fromLabel, requestedUSDC, sourceAvailableUSDC))
					} else if fromIdx == 1 && s.cfg.Vault1Handoff == nil && v.IdleUsdc != nil && requestedUSDC > sourceIdleUSDC+0.005 {
						requiresEarnUnwindInApp = true
						warnings = append(warnings, fmt.Sprintf("Only $%.2f is idle in Earn ($%.2f is currently deployed in Kamino lending). Autonomous Kamino unwind from Earn is not yet enabled — withdraw from Earn to Cash in the Loyal app at %s/app/earn, or move from Earn MAX / Cash instead.", sourceIdleUSDC, sourceDeployedUSDC, s.appOrigin()))
					}
					break
				}
			}
		}
	}

	now := s.nowUTC()
	guard := s.evaluateFeeGuard(ctx, ac.Grant, fromIdx, toIdx, amountRaw, emPrev.EntryFeeBps, now)
	if !guard.Allowed {
		warnings = append(warnings, guard.Reason)
	}

	formattedAmt := txguard.FormatRawAmount(amountRaw, 6)
	if mode == "preview" {
		resp := map[string]any{
			"mode":                        "preview",
			"action":                      "move",
			"from_account":                fromLabel,
			"to_account":                  toLabel,
			"amount_usdc":                 formattedAmt,
			"entry_fee_bps":               emPrev.EntryFeeBps,
			"entry_fee_usd":               fmt.Sprintf("%.2f", emPrev.EntryFeeUSD),
			"source_apy_pct":              emPrev.SourceAPYPct,
			"target_apy_pct":              emPrev.TargetAPYPct,
			"estimated_break_even_days":   emPrev.BreakEvenDays,
			"liquidity_note":              emPrev.LiquidityNote,
			"waiting_nav_publication":     emPrev.WaitingNAVPublication,
			"allowed_by_guardrails":       guard.Allowed,
			"guardrail_refusal_code":      guard.Code,
			"requires_policy_setup":       needsPolicySetup,
			"requires_earn_onboarding":    needsEarnOnboarding,
			"requires_earn_unwind_in_app": requiresEarnUnwindInApp,
			"sufficient_balance":          sufficientBalance,
			"daily_used_usd":              fmt.Sprintf("%.2f", guard.DailyUsedUSD),
			"daily_cap_usd":               fmt.Sprintf("%.2f", guard.DailyCapUSD),
			"warnings":                    warnings,
		}
		if balanceKnown {
			resp["source_available_usdc"] = fmt.Sprintf("%.2f", sourceAvailableUSDC)
			if fromIdx == 1 {
				resp["source_idle_usdc"] = fmt.Sprintf("%.2f", sourceIdleUSDC)
				resp["source_deployed_usdc"] = fmt.Sprintf("%.2f", sourceDeployedUSDC)
			}
		}
		var summary string
		if toIdx == 2 {
			summary = fmt.Sprintf("Previewed moving %s USDC from %s to %s (entry fee: %d bps / $%.2f, break-even: ~%d days, guardrails ok: %v, sufficient balance: %v).",
				formattedAmt, fromLabel, toLabel, emPrev.EntryFeeBps, emPrev.EntryFeeUSD, emPrev.BreakEvenDays, guard.Allowed, sufficientBalance)
		} else {
			summary = fmt.Sprintf("Previewed moving %s USDC from %s to %s (guardrails ok: %v, sufficient balance: %v, policy ready: %v).",
				formattedAmt, fromLabel, toLabel, guard.Allowed, sufficientBalance, !needsPolicySetup)
		}
		return resp, summary, nil
	}

	if mode != "execute" {
		return nil, "", fmt.Errorf("mode must be preview or execute")
	}
	if !ac.Grant.HasScope(ScopeInternalWrite) {
		return nil, "", fmt.Errorf("insufficient scope: internal:write required")
	}
	idemp := strings.TrimSpace(args.IdempotencyKey)
	if idemp == "" {
		return nil, "", fmt.Errorf("idempotency_key is required in execute mode")
	}
	if !sufficientBalance {
		return nil, "", fmt.Errorf("insufficient_balance: requested %s USDC from %s but available balance is $%.2f", formattedAmt, fromLabel, sourceAvailableUSDC)
	}
	if requiresEarnUnwindInApp {
		return nil, "", fmt.Errorf("earn_deployed_unwind_required: only $%.2f is idle in Earn ($%.2f is deployed in Kamino lending); withdraw from Earn at %s/app/earn first", sourceIdleUSDC, sourceDeployedUSDC, s.appOrigin())
	}
	if needsEarnOnboarding {
		return nil, "", fmt.Errorf("earn_onboarding_required: enable Earn at %s/app/earn first", s.appOrigin())
	}
	if needsPolicySetup {
		return nil, "", fmt.Errorf("internal_policy_required: enable Move Inside Loyal (1 signature) at %s/app/agents", s.appOrigin())
	}
	if toIdx == 2 && emPrev.WaitingNAVPublication {
		return nil, "", fmt.Errorf("deposit_waiting_nav_publication: Earn MAX NAV publication is pending")
	}
	if !guard.Allowed {
		s.metrics.IncGuardrailRefusal(guard.Code)
		gid := ac.Grant.ID
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			GrantID:       &gid,
			WalletAddress: ac.WalletAddress,
			Assistant:     ac.Grant.Assistant,
			EventKind:     "guardrail_refused",
			ToolName:      "move_internal",
			Outcome:       "blocked",
			Detail:        map[string]any{"code": guard.Code, "reason": guard.Reason, "from_vault": fromIdx, "to_vault": toIdx, "amount_raw": amountRaw},
		})
		return nil, "", fmt.Errorf("%s: %s", guard.Code, guard.Reason)
	}

	// Pre-broadcast idempotency lock
	moveRec, created, err := s.store.CreateOrGetInternalMove(ctx, InternalMoveRecord{
		ID:             uuid.NewString(),
		GrantID:        ac.Grant.ID,
		WalletAddress:  ac.WalletAddress,
		SettingsPDA:    ac.SettingsPDA,
		IdempotencyKey: idemp,
		Action:         "move",
		FromVault:      fromIdx,
		ToVault:        toIdx,
		AmountRaw:      amountRaw,
		EntryFeeBps:    emPrev.EntryFeeBps,
		EntryFeeUSD:    fmt.Sprintf("%.2f", emPrev.EntryFeeUSD),
		BreakEvenDays:  emPrev.BreakEvenDays,
		Status:         "reserved",
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	if err != nil {
		return nil, "", err
	}
	if !created {
		return s.formatInternalMoveResponse(moveRec)
	}

	// Vault 1 (Earn) unwind path: acquire exit reservation lock FIRST to block
	// autodeposit/Earn worker from re-depositing unwound USDC into Kamino!
	if fromIdx == 1 {
		res, err := s.store.CreateVaultExitReservation(ctx, VaultExitReservation{
			ID:            uuid.NewString(),
			WalletAddress: ac.WalletAddress,
			SettingsPDA:   ac.SettingsPDA,
			Vault1Address: v1.String(),
			MoveID:        moveRec.ID,
			AmountRaw:     amountRaw,
			TargetVault:   toIdx,
			Status:        "active",
			ExpiresAt:     now.Add(ExitReservationTTL),
			CreatedAt:     now,
			UpdatedAt:     now,
		})
		if err != nil {
			return nil, "", fmt.Errorf("acquire Vault 1 exit reservation: %w", err)
		}
		if s.cfg.Vault1Handoff != nil {
			if err := s.cfg.Vault1Handoff.RequestEarnUnwind(ctx, res); err != nil {
				_ = s.store.UpdateVaultExitReservationStatus(ctx, res.ID, "released", s.nowUTC())
				code := "earn_unwind_failed"
				_, _ = s.store.UpdateInternalMoveStatus(ctx, moveRec.ID, "failed", nil, nil, &code, s.nowUTC())
				return nil, "", fmt.Errorf("request Earn unwind: %w", err)
			}
			moveRec, _ = s.store.UpdateInternalMoveStatus(ctx, moveRec.ID, "awaiting_earn_handoff", nil, nil, nil, s.nowUTC())
			s.sendInternalMoveReceipt(ctx, ac, moveRec, fmt.Sprintf("Queued %s USDC move from %s to %s", formattedAmt, fromLabel, toLabel))
			return s.formatInternalMoveResponse(moveRec)
		}
		// If Vault1Handoff is not wired (funds already idle in Vault 1 / tests), proceed directly with Policy A transfer and release reservation on completion.
		defer func() {
			_ = s.store.UpdateVaultExitReservationStatus(ctx, res.ID, "completed", s.nowUTC())
		}()
	}

	// Co-sign and broadcast Policy A (InternalFundTransfer) (+ Policy B Voltr deposit if targeting Vault 2)
	txSig, err := s.executeCoSignedInternalTransfer(ctx, settings, policyA, policyB, fromIdx, toIdx, amountRaw)
	if err != nil {
		code := "cosigner_exec_failed"
		_, _ = s.store.UpdateInternalMoveStatus(ctx, moveRec.ID, "failed", nil, nil, &code, s.nowUTC())
		return nil, "", err
	}

	sigStr := txSig.String()
	status := "completed"
	if toIdx == 1 && s.cfg.Vault1Handoff != nil {
		if err := s.cfg.Vault1Handoff.NotifyIdleDeposit(ctx, ac.WalletAddress, ac.SettingsPDA, amountRaw, sigStr); err == nil {
			status = "awaiting_earn_handoff"
		}
	}
	moveRec, err = s.store.UpdateInternalMoveStatus(ctx, moveRec.ID, status, &sigStr, nil, nil, s.nowUTC())
	if err != nil {
		return nil, "", err
	}

	s.sendInternalMoveReceipt(ctx, ac, moveRec, fmt.Sprintf("Moved %s USDC from %s to %s", formattedAmt, fromLabel, toLabel))
	return s.formatInternalMoveResponse(moveRec)
}

func (s *Service) handleClaimEarnMax(ctx context.Context, ac AuthContext, mode string, args moveInternalArgs) (any, string, error) {
	if mode == "preview" {
		return map[string]any{
			"mode":   "preview",
			"action": "claim_earn_max",
			"note":   "Claims matured Voltr Earn MAX withdrawal receipt back to Vault 2 USDC and transfers to Cash (Vault 0) via Policy B + Policy A.",
		}, "Previewed claiming matured Earn MAX withdrawal back to Cash.", nil
	}
	if !ac.Grant.HasScope(ScopeInternalWrite) {
		return nil, "", fmt.Errorf("insufficient scope: internal:write required")
	}
	idemp := strings.TrimSpace(args.IdempotencyKey)
	if idemp == "" {
		return nil, "", fmt.Errorf("idempotency_key is required")
	}
	policies, _ := s.store.ListSquadsPoliciesByWallet(ctx, ac.WalletAddress)
	var policyB *SquadsPolicyRecord
	for i := range policies {
		if policies[i].Status == "active" && policies[i].PolicyKind == PolicyKindEarnMaxVoltr {
			policyB = &policies[i]
			break
		}
	}
	if policyB == nil {
		return nil, "", fmt.Errorf("internal_policy_required: enable Move Inside Loyal policy at %s/app/agents", s.appOrigin())
	}
	now := s.nowUTC()
	mv, created, err := s.store.CreateOrGetInternalMove(ctx, InternalMoveRecord{
		ID:             uuid.NewString(),
		GrantID:        ac.Grant.ID,
		WalletAddress:  ac.WalletAddress,
		SettingsPDA:    ac.SettingsPDA,
		IdempotencyKey: idemp,
		Action:         "claim_earn_max",
		FromVault:      2,
		ToVault:        0,
		AmountRaw:      0,
		Status:         "reserved",
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	if err != nil {
		return nil, "", err
	}
	if !created {
		return s.formatInternalMoveResponse(mv)
	}
	settings, _, _, v2, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		return nil, "", err
	}
	sig, err := s.executeCoSignedVoltrClaim(ctx, settings, policyB, v2)
	if err != nil {
		code := "claim_failed"
		_, _ = s.store.UpdateInternalMoveStatus(ctx, mv.ID, "failed", nil, nil, &code, s.nowUTC())
		return nil, "", err
	}
	sigStr := sig.String()
	mv, _ = s.store.UpdateInternalMoveStatus(ctx, mv.ID, "completed", &sigStr, nil, nil, s.nowUTC())
	s.sendInternalMoveReceipt(ctx, ac, mv, "Claimed matured Earn MAX withdrawal")
	return s.formatInternalMoveResponse(mv)
}

func (s *Service) executeCoSignedInternalTransfer(
	ctx context.Context,
	settings solana.PublicKey,
	policyA, policyB *SquadsPolicyRecord,
	fromVault, toVault int,
	amountRaw uint64,
) (solana.Signature, error) {
	if s.cfg.CoSigner == nil {
		return solana.Signature{}, errors.New("agent KMS co-signer is not configured on this server")
	}
	cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
	if err != nil {
		return solana.Signature{}, fmt.Errorf("cosigner public key: %w", err)
	}
	srcVault, _, _ := squads.SmartAccountAddress(settings, uint8(fromVault))
	dstVault, _, _ := squads.SmartAccountAddress(settings, uint8(toVault))
	srcATA, _ := txguard.DeriveATA(srcVault, squads.USDCMint, txguard.SPLTokenProgramID)
	dstATA, _ := txguard.DeriveATA(dstVault, squads.USDCMint, txguard.SPLTokenProgramID)
	policyAPDA, err := solana.PublicKeyFromBase58(policyA.PolicyPDA)
	if err != nil {
		return solana.Signature{}, fmt.Errorf("invalid Policy A PDA")
	}

	ixA, err := squads.ExecuteInternalFundTransfer(squads.ExecuteInternalTransferParams{
		Policy:           policyAPDA,
		Signer:           cosignerPub,
		Settings:         settings,
		SourceIndex:      uint8(fromVault),
		DestinationIndex: uint8(toVault),
		SourceATA:        srcATA,
		DestinationATA:   dstATA,
		Mint:             squads.USDCMint,
		Decimals:         6,
		AmountRaw:        amountRaw,
	})
	if err != nil {
		return solana.Signature{}, err
	}
	solIxs := []solana.Instruction{toSolanaIx(ixA)}

	// When moving into Earn MAX (Vault 2), atomically append Policy B Voltr deposit_vault!
	if toVault == 2 && policyB != nil {
		policyBPDA, err := solana.PublicKeyFromBase58(policyB.PolicyPDA)
		if err != nil {
			return solana.Signature{}, fmt.Errorf("invalid Policy B PDA")
		}
		voltrIx, err := buildVoltrDepositVaultIx(dstVault, dstATA, amountRaw)
		if err != nil {
			return solana.Signature{}, err
		}
		ixB, err := squads.ExecuteTransactionSyncV2(squads.ExecuteSync{
			Policy:            policyBPDA,
			Signer:            cosignerPub,
			AccountIndex:      2,
			ConstraintIndexes: []byte{0},
			Inner:             []squads.Instruction{voltrIx},
		})
		if err != nil {
			return solana.Signature{}, err
		}
		solIxs = append(solIxs, toSolanaIx(ixB))
	}

	return s.signAndBroadcastCoSigned(ctx, cosignerPub, solIxs)
}

func (s *Service) executeCoSignedVoltrClaim(
	ctx context.Context,
	settings solana.PublicKey,
	policyB *SquadsPolicyRecord,
	vault2 solana.PublicKey,
) (solana.Signature, error) {
	if s.cfg.CoSigner == nil {
		return solana.Signature{}, errors.New("agent KMS co-signer is not configured on this server")
	}
	cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
	if err != nil {
		return solana.Signature{}, err
	}
	policyBPDA, err := solana.PublicKeyFromBase58(policyB.PolicyPDA)
	if err != nil {
		return solana.Signature{}, err
	}
	v2USDC, _ := txguard.DeriveATA(vault2, squads.USDCMint, txguard.SPLTokenProgramID)
	claimIx, err := buildVoltrWithdrawVaultIx(vault2, v2USDC)
	if err != nil {
		return solana.Signature{}, err
	}
	ixB, err := squads.ExecuteTransactionSyncV2(squads.ExecuteSync{
		Policy:            policyBPDA,
		Signer:            cosignerPub,
		AccountIndex:      2,
		ConstraintIndexes: []byte{2},
		Inner:             []squads.Instruction{claimIx},
	})
	if err != nil {
		return solana.Signature{}, err
	}
	_ = settings
	return s.signAndBroadcastCoSigned(ctx, cosignerPub, []solana.Instruction{toSolanaIx(ixB)})
}

func (s *Service) signAndBroadcastCoSigned(ctx context.Context, cosignerPub solana.PublicKey, ixs []solana.Instruction) (solana.Signature, error) {
	bh := solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi")
	if s.cfg.RPC != nil {
		var err error
		bh, _, _, err = s.cfg.RPC.Blockhash(ctx, rpc.CommitmentConfirmed, 0)
		if err != nil {
			return solana.Signature{}, fmt.Errorf("fetch blockhash: %w", err)
		}
	}
	tx, err := solana.NewTransaction(ixs, bh, solana.TransactionPayer(cosignerPub))
	if err != nil {
		return solana.Signature{}, fmt.Errorf("compile cosigned tx: %w", err)
	}
	signStart := time.Now()
	signErr := s.cfg.CoSigner.SignTransaction(ctx, tx)
	s.metrics.ObserveKMSSign("internal_move", time.Since(signStart), signErr)
	if signErr != nil {
		return solana.Signature{}, fmt.Errorf("kms cosign: %w", signErr)
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		return solana.Signature{}, err
	}
	if s.cfg.Broadcaster != nil {
		return s.cfg.Broadcaster.SendSignedTransaction(ctx, wire)
	}
	// Deterministic signature when running offline without a live broadcaster
	return tx.Signatures[0], nil
}

func toSolanaIx(ix squads.Instruction) solana.Instruction {
	metas := make([]*solana.AccountMeta, len(ix.Accounts))
	for i := range ix.Accounts {
		m := ix.Accounts[i]
		metas[i] = &m
	}
	return solana.NewInstruction(ix.ProgramID, metas, ix.Data)
}

func deriveVoltrPDAs(vault2 solana.PublicKey) (protocol, lpMint, lpMintAuth, idleAuth, idleATA, userLPATA, receipt, escrowLPATA solana.PublicKey, err error) {
	vaultSeed := squads.EarnMaxVault[:]
	protocol, _, err = solana.FindProgramAddress([][]byte{[]byte("protocol")}, voltr.ProgramID)
	if err != nil {
		return
	}
	lpMint, _, err = solana.FindProgramAddress([][]byte{[]byte("vault_lp_mint"), vaultSeed}, voltr.ProgramID)
	if err != nil {
		return
	}
	lpMintAuth, _, err = solana.FindProgramAddress([][]byte{[]byte("vault_lp_mint_auth"), vaultSeed}, voltr.ProgramID)
	if err != nil {
		return
	}
	idleAuth, _, err = solana.FindProgramAddress([][]byte{[]byte("vault_asset_idle_auth"), vaultSeed}, voltr.ProgramID)
	if err != nil {
		return
	}
	idleATA, err = txguard.DeriveATA(idleAuth, squads.USDCMint, txguard.SPLTokenProgramID)
	if err != nil {
		return
	}
	userLPATA, err = txguard.DeriveATA(vault2, lpMint, txguard.SPLTokenProgramID)
	if err != nil {
		return
	}
	receipt, _, err = voltr.WithdrawalReceiptAddress(squads.EarnMaxVault, vault2)
	if err != nil {
		return
	}
	escrowLPATA, err = txguard.DeriveATA(receipt, lpMint, txguard.SPLTokenProgramID)
	return
}

func buildVoltrDepositVaultIx(vault2, v2USDC solana.PublicKey, amountRaw uint64) (squads.Instruction, error) {
	protocol, lpMint, lpMintAuth, idleAuth, idleATA, userLPATA, _, _, err := deriveVoltrPDAs(vault2)
	if err != nil {
		return squads.Instruction{}, err
	}
	data := append([]byte(nil), squads.VoltrDepositVaultDisc...)
	data = binary.LittleEndian.AppendUint64(data, amountRaw)
	return squads.Instruction{
		ProgramID: voltr.ProgramID,
		Accounts: []solana.AccountMeta{
			{PublicKey: vault2, IsSigner: true},
			{PublicKey: protocol},
			{PublicKey: squads.EarnMaxVault, IsWritable: true},
			{PublicKey: squads.USDCMint},
			{PublicKey: lpMint, IsWritable: true},
			{PublicKey: v2USDC, IsWritable: true},
			{PublicKey: idleATA, IsWritable: true},
			{PublicKey: idleAuth},
			{PublicKey: userLPATA, IsWritable: true},
			{PublicKey: lpMintAuth},
			{PublicKey: txguard.SPLTokenProgramID},
			{PublicKey: txguard.SPLTokenProgramID},
			{PublicKey: txguard.SystemProgramID},
		},
		Data: data,
	}, nil
}

func buildVoltrWithdrawVaultIx(vault2, v2USDC solana.PublicKey) (squads.Instruction, error) {
	protocol, lpMint, _, idleAuth, idleATA, _, receipt, escrowLPATA, err := deriveVoltrPDAs(vault2)
	if err != nil {
		return squads.Instruction{}, err
	}
	return squads.Instruction{
		ProgramID: voltr.ProgramID,
		Accounts: []solana.AccountMeta{
			{PublicKey: vault2, IsSigner: true, IsWritable: true},
			{PublicKey: protocol},
			{PublicKey: squads.EarnMaxVault, IsWritable: true},
			{PublicKey: squads.USDCMint},
			{PublicKey: lpMint, IsWritable: true},
			{PublicKey: escrowLPATA, IsWritable: true},
			{PublicKey: idleATA, IsWritable: true},
			{PublicKey: idleAuth, IsWritable: true},
			{PublicKey: v2USDC, IsWritable: true},
			{PublicKey: receipt, IsWritable: true},
			{PublicKey: txguard.SPLTokenProgramID},
			{PublicKey: txguard.SPLTokenProgramID},
			{PublicKey: txguard.SystemProgramID},
		},
		Data: append([]byte(nil), squads.VoltrWithdrawVaultDisc...),
	}, nil
}

func (s *Service) sendInternalMoveReceipt(ctx context.Context, ac AuthContext, mv InternalMoveRecord, title string) {
	if s.cfg.Alerts == nil {
		return
	}
	_ = s.cfg.Alerts.SendActionReceipt(ctx, AlertPayload{
		WalletAddress:   ac.WalletAddress,
		IntentID:        mv.ID,
		IdempotencyName: "agent-internal-move:" + mv.ID,
		Title:           fmt.Sprintf("%s: %s", ac.Grant.Name, title),
		Body:            "Autonomous internal move executed inside your Smart Account. Open Loyal to view or pause agents.",
		Route:           "/app/agents?view=hub",
		DeepLinkURL:     s.appOrigin() + "/app/agents?view=hub",
	})
}

func (s *Service) formatInternalMoveResponse(mv InternalMoveRecord) (any, string, error) {
	resp := map[string]any{
		"request_id":      mv.ID,
		"action":          mv.Action,
		"from_vault":      mv.FromVault,
		"to_vault":        mv.ToVault,
		"amount_usdc":     txguard.FormatRawAmount(mv.AmountRaw, 6),
		"entry_fee_bps":   mv.EntryFeeBps,
		"entry_fee_usd":   mv.EntryFeeUSD,
		"break_even_days": mv.BreakEvenDays,
		"status":          mv.Status,
	}
	if mv.TxSignature != nil {
		resp["tx_signature"] = *mv.TxSignature
	}
	summary := fmt.Sprintf("Internal move %s (%s USDC, Vault %d -> Vault %d) status: %s.", mv.ID, txguard.FormatRawAmount(mv.AmountRaw, 6), mv.FromVault, mv.ToVault, mv.Status)
	return resp, summary, nil
}

// ---------- Policy Setup, Confirm, Revoke & Guardrails (called by loyal-web) ----------

type PreparePolicyTxResponse struct {
	UnsignedTxBase64  string               `json:"unsignedTxBase64"`
	Policies          []SquadsPolicyRecord `json:"policies"`
	RevokedPolicyPDAs []string             `json:"revokedPolicyPdas,omitempty"`
	CoSignerPubkey    string               `json:"cosignerPubkey"`
}

// nextPolicySeed derives the next monotonic Squads policy seed matching
// on-chain settings.PolicySeed + 1 (or 1 for a fresh Smart Account).
func (s *Service) nextPolicySeed(ctx context.Context, wallet string, settings solana.PublicKey) uint64 {
	if s.cfg.RPC != nil && !settings.IsZero() {
		if _, accts, err := s.cfg.RPC.Accounts(ctx, []solana.PublicKey{settings}, rpc.CommitmentConfirmed, 0); err == nil && len(accts) > 0 && accts[0] != nil {
			if decoded, dErr := squads.DecodeSettings(accts[0]); dErr == nil {
				if decoded.PolicySeed != nil {
					return *decoded.PolicySeed + 1
				}
				return 1
			}
		}
	}
	var maxSeed uint64
	if existing, err := s.store.ListSquadsPoliciesByWallet(ctx, wallet); err == nil {
		for _, p := range existing {
			if p.PolicySeed > maxSeed {
				maxSeed = p.PolicySeed
			}
		}
	}
	return maxSeed + 1
}

// PrepareInternalMovesPolicySetup constructs a single-signature Squads
// execute_settings_transaction_sync bundling Policy A (InternalFundTransfer)
// and Policy B (Vault 2 Voltr ProgramInteraction — zero Kamino).
func (s *Service) PrepareInternalMovesPolicySetup(ctx context.Context, wallet, settingsPDA string) (PreparePolicyTxResponse, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		return PreparePolicyTxResponse{}, err
	}
	if s.cfg.CoSigner == nil {
		return PreparePolicyTxResponse{}, errors.New("agent KMS co-signer is not configured")
	}
	cosignerPub, err := s.cfg.CoSigner.PublicKey(ctx)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	settings, _, _, v2, err := s.vaultAddresses(settingsPDA)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	authority, err := solana.PublicKeyFromBase58(wallet)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	v2USDC, err := txguard.DeriveATA(v2, squads.USDCMint, txguard.SPLTokenProgramID)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	_, _, _, _, _, v2LPATA, v2Receipt, v2EscrowLP, err := deriveVoltrPDAs(v2)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}

	now := s.nowUTC()
	existing, _ := s.store.ListSquadsPoliciesByWallet(ctx, wallet)
	var hasActiveA, hasActiveB bool
	for _, p := range existing {
		if p.Status != "active" || (p.ExpiresAt != nil && !now.Before(*p.ExpiresAt)) {
			continue
		}
		switch p.PolicyKind {
		case PolicyKindInternalTransfer:
			hasActiveA = true
		case PolicyKindEarnMaxVoltr:
			hasActiveB = true
		}
	}
	if hasActiveA && hasActiveB {
		return PreparePolicyTxResponse{
			Policies:       []SquadsPolicyRecord{},
			CoSignerPubkey: cosignerPub.String(),
		}, nil
	}

	nextSeed := s.nextPolicySeed(ctx, wallet, settings)
	expTime := now.Add(MaxGrantLifetime)
	expUnix := expTime.Unix()

	var actions []squads.EncodedSettingsAction
	var pending []SquadsPolicyRecord

	if !hasActiveA {
		seedA := nextSeed
		nextSeed++
		actA, err := squads.EncodeInternalFundTransferPolicyAction(squads.InternalTransferPolicyParams{
			Settings:    settings,
			PolicySeed:  seedA,
			Delegate:    cosignerPub,
			ExpiresUnix: &expUnix,
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		actions = append(actions, actA)
		pending = append(pending, SquadsPolicyRecord{
			WalletAddress:  wallet,
			SettingsPDA:    settingsPDA,
			PolicyKind:     PolicyKindInternalTransfer,
			PolicyPDA:      actA.PolicyPDA.String(),
			PolicySeed:     seedA,
			CoSignerPubkey: cosignerPub.String(),
			KMSKeyAlias:    s.cfg.CoSigner.KeyAlias(),
			Status:         "pending_signature",
			Config:         map[string]any{"vaults": []int{0, 1, 2}, "mint": squads.USDCMint.String()},
			ExpiresAt:      &expTime,
			CreatedAt:      now,
		})
	}
	if !hasActiveB {
		seedB := nextSeed
		actB, err := squads.EncodeEarnMaxVoltrPolicyAction(squads.EarnMaxVoltrPolicyParams{
			Settings:       settings,
			PolicySeed:     seedB,
			Delegate:       cosignerPub,
			Vault2:         v2,
			Vault2USDCATA:  v2USDC,
			Vault2LPATA:    v2LPATA,
			Vault2EscrowLP: v2EscrowLP,
			Vault2Receipt:  v2Receipt,
			ExpiresUnix:    &expUnix,
		})
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		actions = append(actions, actB)
		pending = append(pending, SquadsPolicyRecord{
			WalletAddress:  wallet,
			SettingsPDA:    settingsPDA,
			PolicyKind:     PolicyKindEarnMaxVoltr,
			PolicyPDA:      actB.PolicyPDA.String(),
			PolicySeed:     seedB,
			CoSignerPubkey: cosignerPub.String(),
			KMSKeyAlias:    s.cfg.CoSigner.KeyAlias(),
			Status:         "pending_signature",
			Config:         map[string]any{"vault": 2, "voltrVault": squads.EarnMaxVault.String()},
			ExpiresAt:      &expTime,
			CreatedAt:      now,
		})
	}

	rentPayer := s.cfg.FeePayer
	if rentPayer.IsZero() {
		rentPayer = authority
	}
	settingsIx, err := squads.BuildSettingsSyncInstruction(settings, authority, rentPayer, actions)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}

	bh := solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi")
	if s.cfg.RPC != nil {
		if liveBH, _, _, bErr := s.cfg.RPC.Blockhash(ctx, rpc.CommitmentConfirmed, 0); bErr == nil {
			bh = liveBH
		}
	}
	tx, err := solana.NewTransaction([]solana.Instruction{toSolanaIx(settingsIx)}, bh, solana.TransactionPayer(rentPayer))
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}

	created := make([]SquadsPolicyRecord, 0, len(pending))
	for _, rec := range pending {
		saved, err := s.store.UpsertSquadsPolicy(ctx, rec)
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		created = append(created, saved)
	}

	return PreparePolicyTxResponse{
		UnsignedTxBase64: base64.StdEncoding.EncodeToString(wire),
		Policies:         created,
		CoSignerPubkey:   cosignerPub.String(),
	}, nil
}

func (s *Service) ConfirmPoliciesActivated(ctx context.Context, wallet string, policyPDAs []string, txSignature string) ([]SquadsPolicyRecord, error) {
	sig := strings.TrimSpace(txSignature)
	now := s.nowUTC()
	var updated []SquadsPolicyRecord
	for _, pda := range policyPDAs {
		rec, err := s.store.UpdateSquadsPolicyStatus(ctx, wallet, strings.TrimSpace(pda), "active", &sig, now)
		if err != nil {
			return nil, err
		}
		// Mark any atomically replaced prior policies as revoked.
		if rec.Config != nil {
			if rawPrev, ok := rec.Config["replacesPolicies"]; ok {
				switch prevList := rawPrev.(type) {
				case []string:
					for _, prev := range prevList {
						_, _ = s.store.UpdateSquadsPolicyStatus(ctx, wallet, prev, "revoked", &sig, now)
					}
				case []any:
					for _, item := range prevList {
						if prev, ok := item.(string); ok && prev != "" {
							_, _ = s.store.UpdateSquadsPolicyStatus(ctx, wallet, prev, "revoked", &sig, now)
						}
					}
				}
			}
		}
		// Link active trusted destinations to the newly confirmed Policy C2 PDA.
		if rec.PolicyKind == PolicyKindTrustedDestinations {
			if dests, dErr := s.store.ListTrustedDestinationsByWallet(ctx, wallet); dErr == nil {
				pdaCopy := rec.PolicyPDA
				for _, d := range dests {
					d.PolicyPDA = &pdaCopy
					d.Status = "active"
					_, _ = s.store.UpsertTrustedDestination(ctx, d)
				}
			}
		}
		updated = append(updated, rec)
	}
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		WalletAddress: wallet,
		EventKind:     "policy_activated",
		Outcome:       "ok",
		Detail:        map[string]any{"policy_pdas": policyPDAs, "tx_signature": sig},
	})
	return updated, nil
}

func (s *Service) PreparePolicyRevoke(ctx context.Context, wallet, settingsPDA string, policyPDAs []string) (PreparePolicyTxResponse, error) {
	settings, err := solana.PublicKeyFromBase58(settingsPDA)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	authority, err := solana.PublicKeyFromBase58(wallet)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	if len(policyPDAs) == 0 {
		existing, _ := s.store.ListSquadsPoliciesByWallet(ctx, wallet)
		for _, p := range existing {
			if p.Status == "active" {
				policyPDAs = append(policyPDAs, p.PolicyPDA)
			}
		}
	}
	if len(policyPDAs) == 0 {
		return PreparePolicyTxResponse{}, ErrNotFound
	}
	var actions []squads.EncodedSettingsAction
	for _, pdaStr := range policyPDAs {
		pk, err := solana.PublicKeyFromBase58(strings.TrimSpace(pdaStr))
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		act, err := squads.EncodePolicyRemoveAction(pk)
		if err != nil {
			return PreparePolicyTxResponse{}, err
		}
		actions = append(actions, act)
	}
	rentPayer := s.cfg.FeePayer
	if rentPayer.IsZero() {
		rentPayer = authority
	}
	ix, err := squads.BuildSettingsSyncInstruction(settings, authority, rentPayer, actions)
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	bh := solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi")
	if s.cfg.RPC != nil {
		if liveBH, _, _, bErr := s.cfg.RPC.Blockhash(ctx, rpc.CommitmentConfirmed, 0); bErr == nil {
			bh = liveBH
		}
	}
	tx, err := solana.NewTransaction([]solana.Instruction{toSolanaIx(ix)}, bh, solana.TransactionPayer(rentPayer))
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		return PreparePolicyTxResponse{}, err
	}
	return PreparePolicyTxResponse{
		UnsignedTxBase64: base64.StdEncoding.EncodeToString(wire),
	}, nil
}

func (s *Service) ConfirmPoliciesRevoked(ctx context.Context, wallet string, policyPDAs []string, txSignature string) error {
	sig := strings.TrimSpace(txSignature)
	now := s.nowUTC()
	for _, pda := range policyPDAs {
		_, _ = s.store.UpdateSquadsPolicyStatus(ctx, wallet, strings.TrimSpace(pda), "revoked", &sig, now)
	}
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		WalletAddress: wallet,
		EventKind:     "policy_revoked",
		Outcome:       "ok",
		Detail:        map[string]any{"policy_pdas": policyPDAs, "tx_signature": sig},
	})
	return nil
}
