package webapp

// The earn-state family serves the wallet-state reads and the position
// reconciliation write:
//
//	GET, HEAD /api/smart-accounts/yield-optimization/earn-state
//	GET  /api/smart-accounts/yield-optimization/position
//	POST /api/smart-accounts/yield-optimization/position/reconcile
//	POST /api/smart-accounts/yield-optimization/realtime/token
//
// Earn-state runs five independent loads, each degraded into loadErrors +
// null on failure; the position load also runs the reconcile writers, so
// this is a read family with a bounded write blast radius.

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

var earnStateYieldGrants = []Grant{
	TableGrant("loyal_yield.managed_vaults", "SELECT"),
	TableGrant("loyal_yield.managed_vaults", "UPDATE"),
	TableGrant("loyal_yield.route_policies", "SELECT"),
	TableGrant("loyal_yield.user_yield_positions", "SELECT"),
	TableGrant("loyal_yield.user_yield_positions", "UPDATE"),
	TableGrant("loyal_yield.user_yield_position_holding_events", "SELECT"),
	TableGrant("loyal_yield.user_yield_position_holding_events", "INSERT"),
	TableGrant("loyal_yield.vault_position_snapshots", "INSERT"),
	TableGrant("loyal_yield.vault_position_snapshots", "UPDATE"),
	TableGrant("loyal_yield.vault_position_snapshot_positions", "SELECT"),
	TableGrant("loyal_yield.vault_position_snapshot_positions", "INSERT"),
	TableGrant("loyal_yield.vault_reserve_positions_current", "SELECT"),
	TableGrant("loyal_yield.vault_reserve_positions_current", "DELETE"),
	TableGrant("loyal_yield.vault_reserve_positions_current", "INSERT"),
	TableGrant("loyal_yield.vault_idle_token_balances_current", "SELECT"),
	TableGrant("loyal_yield.vault_idle_token_balances_current", "DELETE"),
	TableGrant("loyal_yield.vault_idle_token_balances_current", "INSERT"),
	TableGrant("loyal_yield.rebalance_decisions", "SELECT"),
	TableGrant("loyal_yield.earn_deposit_onboarding_attempts", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_targets", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_policies", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_executions", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_scheduled_slots", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_surplus_lots", "SELECT"),
	TableGrant("loyal_yield.balance_sweep_lot_claims", "SELECT"),
	TableGrant("loyal_yield.cross_mint_swap_policies", "SELECT"),
	TableGrant("loyal_yield.cross_mint_vault_opt_ins", "SELECT"),
}

var earnStateFamily = earnFamily{
	name:        "earn state",
	yieldGrants: earnStateYieldGrants,
	ready: func(h earnRoutes) bool {
		return h.signedIn() && h.YieldDB != nil && h.Timescale != nil && !h.policySignerCompromised()
	},
	register: earnRoutes.registerState,
}

type earnStateOutput struct {
	CacheControl string `header:"Cache-Control"`
	Body         EarnStateResponse
}

func stateLoad(name string, failed *bool, load func() error) {
	if err := load(); err != nil {
		slog.Warn("earn-state failed to load part; returning null", "part", name, "error", err)
		*failed = true
	}
}

func (h earnRoutes) registerState(api huma.API) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		huma.Register(api, huma.Operation{
			OperationID: strings.ToLower(method) + "-earn-state",
			Method:      method,
			Path:        "/api/smart-accounts/yield-optimization/earn-state",
			Summary:     "Complete Earn state for the signed-in wallet",
			Responses:   errorResponses[routeError](api, 401, 409, 503),
			Hidden:      method == http.MethodHead,
		}, h.earnState)
	}
	h.registerPosition(api)
	h.registerReconcile(api)
	h.registerRealtime(api)
	h.registerPolicyRotatePrepare(api)
}

func (h earnRoutes) stateCurrentTotalAmountRaw(ctx context.Context, settings, wallet, vaultPubkey string) (int64, error) {
	reserveRows, err := h.stateCurrentReserveRows(ctx, settings, wallet, vaultPubkey)
	if err != nil {
		return 0, err
	}
	idleRows, err := h.stateCurrentIdleRows(ctx, settings, wallet, vaultPubkey)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, row := range reserveRows {
		total += row.AmountRaw
	}
	for _, row := range idleRows {
		total += row.AmountRaw
	}
	return total, nil
}

func (h earnRoutes) earnState(ctx context.Context, in *sessionRequest) (*earnStateOutput, error) {
	if h.policySignerCompromised() {
		return nil, earnError(http.StatusServiceUnavailable, "policy_signer_compromised",
			"Earn policy signer is configured to a retired compromised key and cannot serve requests.")
	}
	account, err := h.account(ctx, in.SessionInput)
	if err != nil {
		return nil, earnUnavailable("earn-state auth", err, "unauthenticated", "No active auth session.")
	}
	settings := account.Settings.String()
	wallet := account.Wallet.String()
	vaultPubkey := account.Vault.String()

	var positionFailed, policyFailed, onboardingFailed, autodepositFailed, autoswapFailed bool

	var position *stateYieldPositionRow
	stateLoad("position", &positionFailed, func() error {
		var err error
		position, err = h.reconciledActiveYieldPosition(ctx, account)
		return err
	})

	var pair *RoutePolicyPair
	stateLoad("policy", &policyFailed, func() error {
		var err error
		pair, err = h.activePolicyPair(ctx, account)
		return err
	})

	var attempt *stateOnboardingAttemptRow
	stateLoad("onboarding", &onboardingFailed, func() error {
		var err error
		attempt, err = h.stateOnboardingAttempt(ctx, settings, wallet, vaultPubkey)
		return err
	})

	var autodeposit *EarnStateAutodeposit
	stateLoad("autodeposit", &autodepositFailed, func() error {
		target, policy, err := h.stateAutodepositState(ctx, settings, wallet)
		if err != nil || target == nil {
			return err
		}
		deposited, err := h.statePeriodDepositSum(ctx, target)
		if err != nil {
			return err
		}
		sweeps := []statePendingSweepRow{}
		if stateAutodepositStatus(target.Active, target.ChainStatus) == "active" {
			sweeps, err = h.statePendingSweeps(ctx, target)
			if err != nil {
				return err
			}
		}
		serialized := serializeEarnStateAutodeposit(*target, policy, deposited, sweeps)
		autodeposit = &serialized
		return nil
	})

	var autoswap *EarnStateAutoswap
	var autoswapIndex *EarnStateAutoswapIndex
	stateLoad("autoswap", &autoswapFailed, func() error {
		var err error
		autoswap, autoswapIndex, err = h.stateCrossMintSnapshot(ctx, string(account.Cluster), settings, wallet, vaultPubkey)
		return err
	})

	var positionOut *EarnStatePosition
	totalRaw := int64(0)
	if position != nil {
		totalRaw, err = h.stateCurrentTotalAmountRaw(ctx, settings, wallet, position.VaultPubkey)
		if err != nil {
			slog.Warn("earn-state failed to load current holdings total", "error", err)
			totalRaw = position.CurrentAmountRaw
		}
		if totalRaw <= 0 {
			totalRaw = position.CurrentAmountRaw
		}
		serialized := serializeEarnStatePosition(*position, totalRaw)
		positionOut = &serialized
	}

	loadErrors := map[string]bool{}
	for name, failed := range map[string]bool{
		"position": positionFailed, "policy": policyFailed,
		"onboarding": onboardingFailed, "autodeposit": autodepositFailed,
		"autoswap": autoswapFailed,
	} {
		if failed {
			loadErrors[name] = true
		}
	}

	canEnroll := false
	if raw := os.Getenv("EARN_AUTOSWAP_ENABLED_WALLETS"); raw != "" {
		enabled, envErr := earnAutoswapEnrollmentEnabled(raw, wallet)
		if envErr != nil {
			slog.Warn("earn-state autoswap enrollment configuration is invalid", "error", envErr)
		}
		canEnroll = enabled
	}

	canonical, _, err := squads.SmartAccountAddress(account.Settings, 0)
	if err != nil {
		return nil, earnUnavailable("earn-state canonical vault", err, "state_unavailable", "Earn state is unavailable.")
	}

	var policyOut *EarnStatePolicy
	if pair != nil {
		policyOut = serializeEarnStatePolicy(pair.Route, pair.Setup)
	}
	var rotation earnPolicyRotationStatus
	if !h.PolicySigner.IsZero() && !isCompromisedPolicySigner(h.PolicySigner) {
		rotation = h.detectEarnPolicyRotation(ctx, account, pair)
	}
	retiredPolicyAddresses := rotation.RetiredPolicyAddresses
	policyRotationRequired := rotation.Required

	var idle idleVault
	if (position == nil && !positionFailed) || policyRotationRequired {
		idle = h.idleVaultOrNone(ctx, account)
	}
	if position == nil && !positionFailed {
		if shown := idle.position(account); shown != nil {
			serialized := serializeEarnStatePosition(*shown, shown.CurrentAmountRaw)
			positionOut = &serialized
		}
	}
	var idleReturn *EarnIdleReturn
	if policyRotationRequired && !autodepositFailed {
		idleReturn = idle.returnOffer(account, position != nil || positionFailed, autodeposit != nil && autodeposit.Status == "active")
	}
	nextStep := stateOnboardingNextStep(attempt, position != nil, pair != nil, pair != nil && pair.Setup != nil)

	return &earnStateOutput{
		CacheControl: perWalletCacheControl(),
		Body: EarnStateResponse{
			Autodeposit:            autodeposit,
			Autoswap:               autoswap,
			AutoswapIndex:          autoswapIndex,
			AutoswapAvailable:      autoswap != nil || (canEnroll && position != nil),
			CanonicalVaultPubkey:   canonical.String(),
			IdleReturn:             idleReturn,
			LoadErrors:             loadErrors,
			Onboarding:             serializeEarnStateOnboarding(attempt, nextStep),
			Policy:                 policyOut,
			PolicyRotationRequired: policyRotationRequired,
			Position:               positionOut,
			PolicySignerPublicKey:  h.PolicySigner.String(),
			ProgramID:              squads.ProgramID.String(),
			RetiredPolicyAddresses: retiredPolicyAddresses,
			SettingsPda:            settings,
			Vault:                  EarnStateVault{AccountIndex: int(earnprep.EarnVaultIndex), Pubkey: vaultPubkey},
		},
	}, nil
}
