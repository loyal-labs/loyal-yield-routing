package backyard

import (
	"context"
	"fmt"
	"time"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
)

// KaminoTermRolloverRequest renews a lane's term debt on its own reserve, or,
// for term_consent_revoke, only clears rollover consent left standing.
// PriorSlotEndUnix is the term end the renewal must move.
type KaminoTermRolloverRequest struct {
	RouteLane            string `json:"routeLane"`
	Reason               string `json:"reason"`
	Policy               string `json:"policy"`
	RecentBlockhash      string `json:"recentBlockhash"`
	LastValidBlockHeight int64  `json:"lastValidBlockHeight"`
	PriorSlotEndUnix     int64  `json:"priorSlotEndUnix,omitempty"`
	MaximumFeeLamports   uint64 `json:"maximumFeeLamports"`
}

// compileKaminoTermRolloverMessage arms consent within the policy's bounds,
// rolls the debt into the same reserve and disarms, all in one transaction,
// so consent never outlives the renewal that needed it.
func (m RouteManifest) compileKaminoTermRolloverMessage(r KaminoTermRolloverRequest) ([]byte, error) {
	v := m.vault
	if r.RouteLane != autoAUTOWYLDSLane || !v.RenewTermDebt {
		return nil, staleHold("term_rollover_lane_unreviewed")
	}
	if r.LastValidBlockHeight <= 0 || r.MaximumFeeLamports == 0 || (r.Reason == termRenewReason) != (r.PriorSlotEndUnix > 0) {
		return nil, fmt.Errorf("incomplete term rollover admission")
	}
	policy, err := decodeKey(r.Policy)
	if err != nil {
		return nil, err
	}
	blockhash, err := decodeKey(r.RecentBlockhash)
	if err != nil {
		return nil, err
	}
	route, err := v.route(r.RouteLane)
	if err != nil {
		return nil, err
	}
	delegate, err := m.delegateKey()
	if err != nil {
		return nil, err
	}
	k := route.Kamino
	config := func(w kamino.ConfigWrite) compiledInstruction {
		return kaminoCompiled(kamino.UpdateObligationConfig(kamino.ObligationConfig[solana.PublicKey]{Owner: kaminoKey(k.Vault),
			Obligation: kaminoKey(k.Obligation), BorrowReserve: kaminoKey(k.DebtReserve), LendingMarket: kaminoKey(k.Market)}, w))
	}
	disarm, err := wrapSquadsPolicy(v, policy, delegate, []byte{termRolloverDisarm}, config(termRolloverWrites[termRolloverDisarm]))
	if err != nil {
		return nil, err
	}
	var instructions []compiledInstruction
	switch r.Reason {
	case termConsentRevokeReason:
		instructions = []compiledInstruction{disarm}
	case termRenewReason:
		refresh, err := kaminoRefreshInstructionsForResolvedRoute(KaminoLegRequest{ObligationReserves: []string{k.CollateralReserve, k.DebtReserve}}, route)
		if err != nil {
			return nil, err
		}
		indexes, writes := make([]byte, termRolloverDisarm), make([]compiledInstruction, termRolloverDisarm)
		for i := range writes {
			indexes[i], writes[i] = byte(i), config(termRolloverWrites[i])
		}
		arm, err := wrapSquadsPolicy(v, policy, delegate, indexes, writes...)
		if err != nil {
			return nil, err
		}
		roll := kaminoCompiled(kamino.RolloverFixedTermBorrow(kamino.Rollover{Payer: solana.PublicKey(delegate), Obligation: kaminoKey(k.Obligation),
			LendingMarket: kaminoKey(k.Market), LendingMarketAuthority: kaminoKey(k.MarketAuthority), Reserve: kaminoKey(k.DebtReserve),
			LiquidityMint: kaminoKey(k.DebtMint), LiquiditySupply: kaminoKey(route.DebtLiquiditySupply), TokenProgram: kaminoKey(route.DebtTokenProgram)}))
		instructions = append(refresh, arm, roll, disarm)
	default:
		return nil, fmt.Errorf("unknown term rollover reason %q", r.Reason)
	}
	message, err := compileV1Message(delegate, blockhash, instructions, executionBudget(r.RouteLane, len(instructions)))
	if err != nil {
		return nil, err
	}
	return checkedUnsignedMessage(message)
}

func kaminoTermRolloverEffects(r KaminoTermRolloverRequest) ExpectedEffects {
	return ExpectedEffects{Schema: "loyal-backyard-rwa-expected-effects/v1", Kind: effectsKaminoTermRollover, Conserved: true, Rollover: &r}
}

func prepareKaminoTermRollover(ctx context.Context, rpc *chain.Client, manifest RouteManifest, decision Decision, o Observation) (Observation, KaminoTermRolloverRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	s := o.Snapshot
	want := map[string]termPhase{termRenewReason: termRenewDue, termConsentRevokeReason: termConsentStanding}[decision.Reason]
	if rpc == nil || decision.Action != KaminoTermRollover || decision.Validate() != nil || s.RouteLane != decision.StrategyKey || want == termNone || termPhaseOf(s) != want {
		return o, KaminoTermRolloverRequest{}, staleHold("invalid_term_rollover_preparation")
	}
	blockhash, err := latestBlockhash(ctx, rpc)
	if err != nil {
		return o, KaminoTermRolloverRequest{}, err
	}
	delegate, err := manifest.delegateKey()
	if err != nil {
		return o, KaminoTermRolloverRequest{}, err
	}
	if o.policies, err = observeInstalledPolicies(ctx, rpc, manifest.vault, delegate, s.Slot); err != nil {
		return o, KaminoTermRolloverRequest{}, err
	}
	policy, err := o.policies.account(termRolloverPolicyKey)
	if err != nil {
		return o, KaminoTermRolloverRequest{}, err
	}
	r := KaminoTermRolloverRequest{RouteLane: decision.StrategyKey, Reason: decision.Reason, Policy: policy, RecentBlockhash: blockhash.Blockhash,
		LastValidBlockHeight: blockhash.LastValidBlockHeight, MaximumFeeLamports: compileOnlyMaximumFeeLamports}
	if decision.Reason == termRenewReason {
		r.PriorSlotEndUnix = s.Term.SlotEndUnix
	}
	message, err := manifest.compileKaminoTermRolloverMessage(r)
	if err != nil {
		return o, r, err
	}
	r.MaximumFeeLamports, err = chain.MessageFee(message)
	if err != nil {
		return o, r, staleHoldFrom(err, "message_fee_unpriced")
	}
	return o, r, nil
}
