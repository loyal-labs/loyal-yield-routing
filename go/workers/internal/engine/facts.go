package engine

import (
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Facts are the only health signal a family emits. Alerting rules live in
// Alertmanager; nothing in-process interprets them.
type Facts struct {
	jupiterFacts
	vaultRecovery                *prometheus.GaugeVec
	vaultValue                   *prometheus.GaugeVec
	vaultShareValue              *prometheus.GaugeVec
	vaultShareSupply             *prometheus.GaugeVec
	vaultValued                  *prometheus.GaugeVec
	laneDebt                     *prometheus.GaugeVec
	laneSafetyMargin             *prometheus.GaugeVec
	laneLiquidation              *prometheus.GaugeVec
	laneRiskObserved             *prometheus.GaugeVec
	withdrawalAttention          *prometheus.GaugeVec
	withdrawalObserved           *prometheus.GaugeVec
	navReported                  *prometheus.GaugeVec
	landed                       *prometheus.CounterVec
	failed                       *prometheus.CounterVec
	inflight                     *prometheus.GaugeVec
	progress                     *prometheus.GaugeVec
	lane                         *prometheus.GaugeVec
	payer                        *prometheus.GaugeVec
	oldestDue                    prometheus.Gauge
	fleetReplans                 *prometheus.CounterVec
	fleetSimulations             *prometheus.CounterVec
	fleetMovable                 *prometheus.GaugeVec
	leverageRoom                 *prometheus.GaugeVec
	leverageGap                  *prometheus.GaugeVec
	leverageLanded               *prometheus.CounterVec
	leverageReaction             *prometheus.HistogramVec
	leverageOutages              *prometheus.CounterVec
	termDebtDays                 *prometheus.GaugeVec
	termRollover                 *prometheus.GaugeVec
	stepNoRoom                   *prometheus.CounterVec
	hold                         *prometheus.GaugeVec
	privyGasSpend                *prometheus.GaugeVec
	privyGasRead                 *prometheus.GaugeVec
	bridgePolled                 *prometheus.GaugeVec
	bridgeAdvanced               *prometheus.CounterVec
	bridgeSeen                   *prometheus.GaugeVec
	bridgeRecorded               *prometheus.CounterVec
	bridgeBatchFailed            *prometheus.CounterVec
	bridgeDetected               *prometheus.GaugeVec
	bridgeUnmoved                *prometheus.GaugeVec
	bridgeScanned                *prometheus.GaugeVec
	bridgeScanFailed             *prometheus.GaugeVec
	earnUnscopedCurrentSnapshots prometheus.Gauge
	earnPrincipalDrift           *prometheus.GaugeVec
	retiredKeyBalance            *prometheus.GaugeVec
	retiredKeyTransactions       *prometheus.CounterVec
	retailLegacyPolicyUsers      *prometheus.GaugeVec
	unmovedMu                    sync.Mutex
	unmovedSeries                map[string]map[incomingSeries]struct{}
}

func NewFacts(registerer prometheus.Registerer) *Facts {
	f := &Facts{
		jupiterFacts: newJupiterFacts(registerer),
		vaultRecovery: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_recovery_required", Help: "Vault management is stopped by its persisted manual-recovery latch.",
		}, []string{"vault"}),
		vaultValue: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_net_value_usd", Help: "Fresh certified total vault value, including idle cash and quoted exit costs.",
		}, []string{"vault"}),
		vaultShareValue: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_net_value_per_share", Help: "Certified total NAV raw divided by LP supply including accrued fees; fixed raw-share units for each vault, not a cross-vault price.",
		}, []string{"vault"}),
		vaultValued: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_valued_timestamp_seconds", Help: "Last coherent certified total-vault valuation; unknown evidence never advances it.",
		}, []string{"vault"}),
		vaultShareSupply: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_share_supply_raw", Help: "Observed LP supply including accrued fees; zero distinguishes a drained vault from loss of value.",
		}, []string{"vault"}),
		laneDebt: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_lane_has_debt", Help: "One while a lane has observed borrowing; zero only after a coherent observation proves it cleared.",
		}, []string{"vault", "lane"}),
		laneSafetyMargin: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_safety_ltv_margin_bps", Help: "Worker safety LTV threshold minus current LTV for each borrowed lane; nonpositive requires debt reduction.",
		}, []string{"vault", "lane"}),
		laneLiquidation: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_liquidation_margin_bps", Help: "Liquidation LTV threshold minus current LTV for each borrowed lane.",
		}, []string{"vault", "lane"}),
		laneRiskObserved: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_risk_observed_timestamp_seconds", Help: "Last coherent debt and LTV observation for each borrowed lane.",
		}, []string{"vault", "lane"}),
		withdrawalAttention: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_withdrawal_attention", Help: "Durable Backyard withdrawal requires operator attention.",
		}, []string{"family", "route"}),
		withdrawalObserved: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_withdrawal_observed_timestamp_seconds", Help: "Coherent observation time of durable Backyard withdrawal health.",
		}, []string{"family", "route"}),
		navReported: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_nav_reported_timestamp_seconds", Help: "On-chain time of the vault strategy receipt's last NAV report; no series while the vault holds nothing.",
		}, []string{"family", "route"}),
		landed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_family_landed_total", Help: "Operations that reached their on-chain outcome.",
		}, []string{"family"}),
		failed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_family_failed_total", Help: "Operations that ended without their outcome, by stable code.",
		}, []string{"family", "code"}),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_family_inflight", Help: "Operations signed or sent and not yet terminal.",
		}, []string{"family"}),
		progress: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_family_last_progress_timestamp_seconds", Help: "Last time the family completed a unit of work.",
		}, []string{"family"}),
		lane: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_lane_last_success_timestamp_seconds", Help: "Last tick a lane finished without error; set at start.",
		}, []string{"family", "lane"}),
		payer: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_fee_payer_balance_lamports", Help: "Lamports of a fee payer, read every pass.",
		}, []string{"payer"}),
		oldestDue: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "loyal_autodeposit_oldest_due_lot_age_seconds", Help: "Age of the oldest Autodeposit claim or idle-blocked slot not yet deposited.",
		}),
		fleetReplans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_fleet_capacity_replans_total", Help: "Fleet moves dropped at execution because they no longer fit; the vault is planned again.",
		}, []string{"reason"}),
		fleetSimulations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_fleet_simulation_failures_total", Help: "Fleet execution simulations that failed before admission; the move retries.",
		}, []string{"stage"}),
		fleetMovable: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_fleet_movable_capital_usd", Help: "Capital in a reserve whose move to a better reserve cleared every planner check this cycle.",
		}, []string{"reserve"}),
		leverageRoom: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_leverage_borrow_room_usd", Help: "A held Earn Max lane's debt reserve borrow room in USD at the reserve's oracle price, recomputed on every reserve update.",
		}, []string{"vault", "lane"}),
		leverageGap: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_leverage_gap", Help: "A held Earn Max lane's stored leverage target minus its actual leverage (0 at or above target).",
		}, []string{"vault", "lane"}),
		leverageLanded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_backyard_leverage_up_landed_total", Help: "Earn Max leverage_up borrows that landed and reconciled.",
		}, []string{"vault", "lane"}),
		leverageReaction: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "loyal_backyard_leverage_reaction_seconds", Help: "From the first observed borrow room at or above the minimum, on a lane below its leverage target, to its leverage_up borrow landing.",
			Buckets: []float64{1, 2, 5, 10, 15, 30, 60, 120, 300, 900, 3600},
		}, []string{"vault"}),
		leverageOutages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_backyard_leverage_decision_outages_total", Help: "Earn Max leverage samples that could not be decided (the stored target and approval carry), by sanitized cause.",
		}, []string{"vault", "reason"}),
		termDebtDays: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_term_debt_days_to_maturity", Help: "A held Earn Max lane's days from the chain clock to its term debt's maturity (negative once matured); no series without term debt.",
		}, []string{"vault", "lane"}),
		termRollover: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_term_debt_rollover_enabled", Help: "1 while a held Earn Max lane's observed borrow slot has rollover enabled, else 0; no series without term debt. Consent stands only inside a renewal transaction, so 1 is a fault.",
		}, []string{"vault", "lane"}),
		stepNoRoom: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_backyard_step_no_room_total", Help: "Backyard ticks whose step held because the chain had no room for the move its target wants, by lane and target rule.",
		}, []string{"vault", "lane", "rule"}),
		hold: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_backyard_hold", Help: "Why the last Backyard tick did not move the vault: 1 for its lane and hold reason (at_target, no_room, stale, chain_refused, stopped); no series while it acts.",
		}, []string{"vault", "lane", "reason"}),
		privyGasSpend: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_privy_gas_spend_1h_usd", Help: "Privy gas credits charged in USD over the last hour for every wallet of the app, as of the last successful read.",
		}, nil),
		privyGasRead: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_privy_gas_spend_last_success_timestamp_seconds", Help: "Last time Privy's gas spend was read successfully; 0 until the first read.",
		}, nil),
		bridgePolled: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_transfers_polled", Help: "Open bridge transfers the last tracker tick read from Relay, by their state before the read.",
		}, []string{"state"}),
		bridgeAdvanced: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_bridge_transfers_advanced_total", Help: "Bridge transfers the tracker moved to a new state, by that state.",
		}, []string{"state"}),
		bridgeSeen: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_deposit_requests_seen", Help: "Relay requests on Loyal's open deposit addresses that the last detection pass listed, by origin chain.",
		}, []string{"chain"}),
		bridgeRecorded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_bridge_deposits_recorded_total", Help: "Deposit-address bridge transfers detection inserted, by origin chain and the state they were born in.",
		}, []string{"chain", "state"}),
		bridgeBatchFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_bridge_deposit_batches_failed_total", Help: "Detection batches of deposit addresses whose Relay requests read failed, by origin chain.",
		}, []string{"chain"}),
		bridgeDetected: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_detection_last_success_timestamp_seconds", Help: "Last detection pass that read every batch and inserted every recordable request, by origin chain.",
		}, []string{"chain"}),
		bridgeUnmoved: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_incoming_unmoved", Help: "Token units the last read of a relay_signed EVM wallet found on it with no inbound transfer confirmed for its wallet in 30 minutes, by full lowercase address, chain, asset and whether the amount is under the chain minimum. A read that no longer finds the token sets its series to 0; the series goes when the address leaves the relay_signed routes.",
		}, []string{"address", "chain", "asset", "under_min"}),
		bridgeScanned: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_incoming_scan_last_success_timestamp_seconds", Help: "Last unmoved-funds scan whose database reads succeeded; the process start time until then; no series while the scan is off.",
		}, nil),
		bridgeScanFailed: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_bridge_incoming_scan_failed_addresses", Help: "relay_signed EVM wallets the last unmoved-funds scan could not read from Privy; no series until the first scan.",
		}, nil),
		earnUnscopedCurrentSnapshots: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "loyal_earn_unscoped_current_snapshots", Help: "Active Earn vaults whose is_current vault_position_snapshots row lacks publication_scope=complete_product_vault.",
		}),
		earnPrincipalDrift: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_earn_principal_exceeds_current_positions", Help: "Active Earn positions whose principal_amount_raw exceeds current_amount_raw by more than $1, split by cohort (post_observer or legacy).",
		}, []string{"cohort"}),
		retiredKeyBalance: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_retired_key_balance_lamports", Help: "Observed SOL balance in lamports on a permanently retired compromised key.",
		}, []string{"pubkey"}),
		retiredKeyTransactions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_retired_key_transactions_total", Help: "Solana transactions observed involving a permanently retired compromised key since worker start.",
		}, []string{"pubkey"}),
		retailLegacyPolicyUsers: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "loyal_retail_legacy_policy_users_remaining", Help: "Active Earn smart accounts still holding a legacy retired-signer Squads route policy; no series until the first successful read.",
		}, nil),
		unmovedSeries: map[string]map[incomingSeries]struct{}{},
	}
	registerer.MustRegister(f.withdrawalAttention, f.withdrawalObserved, f.navReported, f.landed, f.failed, f.inflight, f.progress, f.lane, f.payer, f.oldestDue, f.fleetReplans, f.fleetSimulations, f.fleetMovable,
		f.vaultRecovery, f.vaultValue, f.vaultShareValue, f.vaultShareSupply, f.vaultValued, f.laneDebt, f.laneSafetyMargin, f.laneLiquidation, f.laneRiskObserved,
		f.leverageRoom, f.leverageGap, f.leverageLanded, f.leverageReaction, f.leverageOutages, f.termDebtDays, f.termRollover, f.stepNoRoom, f.hold, f.privyGasSpend, f.privyGasRead,
		f.bridgePolled, f.bridgeAdvanced, f.bridgeSeen, f.bridgeRecorded, f.bridgeBatchFailed, f.bridgeDetected, f.bridgeUnmoved, f.bridgeScanned, f.bridgeScanFailed,
		f.earnUnscopedCurrentSnapshots, f.earnPrincipalDrift,
		f.retiredKeyBalance, f.retiredKeyTransactions, f.retailLegacyPolicyUsers)
	return f
}

func (f *Facts) FleetCapacityReplan(reason string) { f.fleetReplans.WithLabelValues(reason).Inc() }

func (f *Facts) FleetSimulationFailed(stage string) { f.fleetSimulations.WithLabelValues(stage).Inc() }

func (f *Facts) FleetMovableCapital(reserve string, usd float64) {
	f.fleetMovable.WithLabelValues(reserve).Set(usd)
}

func (f *Facts) BackyardLeverageRoom(vault, lane string, usd float64) {
	f.leverageRoom.WithLabelValues(vault, lane).Set(usd)
}

func (f *Facts) BackyardLeverageGap(vault, lane string, gap float64, targeted bool) {
	if !targeted {
		f.leverageGap.DeleteLabelValues(vault, lane)
		return
	}
	f.leverageGap.WithLabelValues(vault, lane).Set(gap)
}

func (f *Facts) BackyardLeverageOutage(vault, reason string) {
	f.leverageOutages.WithLabelValues(vault, reason).Inc()
}

func (f *Facts) BackyardStepNoRoom(vault, lane, rule string) {
	f.stepNoRoom.WithLabelValues(vault, lane, rule).Inc()
}

func (f *Facts) BackyardHold(vault, lane, reason string) {
	f.BackyardHoldCleared(vault)
	f.hold.WithLabelValues(vault, lane, reason).Set(1)
}

func (f *Facts) BackyardHoldCleared(vault string) {
	f.hold.DeletePartialMatch(prometheus.Labels{"vault": vault})
}

func (f *Facts) BackyardTermDebtDays(vault, lane string, days float64, owed bool) {
	if !owed {
		f.termDebtDays.DeleteLabelValues(vault, lane)
		return
	}
	f.termDebtDays.WithLabelValues(vault, lane).Set(days)
}

func (f *Facts) BackyardTermRollover(vault, lane string, enabled, observed bool) {
	if !observed {
		f.termRollover.DeleteLabelValues(vault, lane)
		return
	}
	v := 0.0
	if enabled {
		v = 1
	}
	f.termRollover.WithLabelValues(vault, lane).Set(v)
}

func (f *Facts) BackyardLeverageLaneGone(vault, lane string) {
	f.termRollover.DeleteLabelValues(vault, lane)
	f.leverageGap.DeleteLabelValues(vault, lane)
	f.leverageRoom.DeleteLabelValues(vault, lane)
	f.termDebtDays.DeleteLabelValues(vault, lane)
}

func (f *Facts) BackyardLeverageUpLanded(vault, lane string, reaction time.Duration, known bool) {
	f.leverageLanded.WithLabelValues(vault, lane).Inc()
	if known {
		f.leverageReaction.WithLabelValues(vault).Observe(reaction.Seconds())
	}
}

func (f *Facts) BackyardWithdrawalHealth(route string, attention bool, observed time.Time) {
	value := float64(0)
	if attention {
		value = 1
	}
	f.withdrawalAttention.WithLabelValues(string(FamilyBackyard), route).Set(value)
	f.withdrawalObserved.WithLabelValues(string(FamilyBackyard), route).Set(float64(observed.Unix()))
}

func (f *Facts) BackyardRecoveryRequired(vault string, required bool) {
	value := float64(0)
	if required {
		value = 1
	}
	f.vaultRecovery.WithLabelValues(vault).Set(value)
}

func (f *Facts) BackyardValuation(vault string, navRaw, supplyRaw int64, observed time.Time) {
	if navRaw < 0 || supplyRaw < 0 || observed.IsZero() || (supplyRaw == 0 && navRaw != 0) {
		return
	}
	f.vaultValue.WithLabelValues(vault).Set(float64(navRaw) / 1_000_000)
	f.vaultShareSupply.WithLabelValues(vault).Set(float64(supplyRaw))
	f.vaultValued.WithLabelValues(vault).Set(float64(observed.Unix()))
	if supplyRaw == 0 {
		f.vaultShareValue.DeleteLabelValues(vault)
		return
	}
	f.vaultShareValue.WithLabelValues(vault).Set(float64(navRaw) / float64(supplyRaw))
}

func (f *Facts) BackyardLaneRisk(vault, lane string, safetyMargin, liquidationMargin int64, observed time.Time) {
	f.laneDebt.WithLabelValues(vault, lane).Set(1)
	f.laneSafetyMargin.WithLabelValues(vault, lane).Set(float64(safetyMargin))
	f.laneLiquidation.WithLabelValues(vault, lane).Set(float64(liquidationMargin))
	f.laneRiskObserved.WithLabelValues(vault, lane).Set(float64(observed.Unix()))
}

func (f *Facts) BackyardLaneRiskGone(vault, lane string, observed time.Time) {
	f.laneDebt.WithLabelValues(vault, lane).Set(0)
	f.laneSafetyMargin.DeleteLabelValues(vault, lane)
	f.laneLiquidation.DeleteLabelValues(vault, lane)
	f.laneRiskObserved.WithLabelValues(vault, lane).Set(float64(observed.Unix()))
}

func (f *Facts) BackyardNAVReported(route string, reported time.Time) {
	f.navReported.WithLabelValues(string(FamilyBackyard), route).Set(float64(reported.Unix()))
}

func (f *Facts) BackyardNAVDrained(route string) {
	f.navReported.DeleteLabelValues(string(FamilyBackyard), route)
}

func (f *Facts) Landed(family Family) {
	f.landed.WithLabelValues(string(family)).Inc()
	f.Progress(family)
}

func (f *Facts) Failed(family Family, code string) {
	f.failed.WithLabelValues(string(family), code).Inc()
}

func (f *Facts) Inflight(family Family, n int) {
	f.inflight.WithLabelValues(string(family)).Set(float64(n))
}

func (f *Facts) InflightAdd(family Family, delta int) {
	f.inflight.WithLabelValues(string(family)).Add(float64(delta))
}

func (f *Facts) Progress(family Family) {
	f.progress.WithLabelValues(string(family)).Set(float64(time.Now().Unix()))
}

func (f *Facts) LaneSucceeded(family Family, lane string) {
	f.lane.WithLabelValues(string(family), lane).Set(float64(time.Now().Unix()))
}

func (f *Facts) FeePayerBalance(payer string, lamports uint64) {
	f.payer.WithLabelValues(payer).Set(float64(lamports))
}

func (f *Facts) PrivyGasSpendUnread() { f.privyGasRead.WithLabelValues().Set(0) }

func (f *Facts) PrivyGasSpendRead(usd float64) {
	f.privyGasSpend.WithLabelValues().Set(usd)
	f.privyGasRead.WithLabelValues().Set(float64(time.Now().Unix()))
}

func (f *Facts) BridgeTransfersPolled(state string, n int) {
	f.bridgePolled.WithLabelValues(state).Set(float64(n))
}

func (f *Facts) BridgeTransfersAdvanced(state string, n int) {
	f.bridgeAdvanced.WithLabelValues(state).Add(float64(n))
}

func (f *Facts) BridgeDepositRequestsSeen(chain string, n int) {
	f.bridgeSeen.WithLabelValues(chain).Set(float64(n))
}

func (f *Facts) BridgeDepositsRecorded(chain, state string, n int) {
	f.bridgeRecorded.WithLabelValues(chain, state).Add(float64(n))
}

func (f *Facts) BridgeDetectionBatchesFailed(chain string, n int) {
	f.bridgeBatchFailed.WithLabelValues(chain).Add(float64(n))
}

func (f *Facts) BridgeDetectionPassed(chain string) {
	f.bridgeDetected.WithLabelValues(chain).Set(float64(time.Now().Unix()))
}

type IncomingHeld struct {
	Chain, Asset string
	UnderMin     bool
	Units        float64
}

type incomingSeries struct{ chain, asset, underMin string }

func (f *Facts) BridgeIncomingHeld(address string, held []IncomingHeld) {
	f.unmovedMu.Lock()
	defer f.unmovedMu.Unlock()
	now := make(map[incomingSeries]struct{}, len(held))
	for _, h := range held {
		s := incomingSeries{h.Chain, h.Asset, strconv.FormatBool(h.UnderMin)}
		now[s] = struct{}{}
		f.bridgeUnmoved.WithLabelValues(address, s.chain, s.asset, s.underMin).Set(h.Units)
	}
	for s := range f.unmovedSeries[address] {
		if _, ok := now[s]; !ok {
			f.bridgeUnmoved.WithLabelValues(address, s.chain, s.asset, s.underMin).Set(0)
		}
	}
	f.unmovedSeries[address] = now
}

func (f *Facts) BridgeIncomingRouteGone(address string) {
	f.unmovedMu.Lock()
	defer f.unmovedMu.Unlock()
	f.bridgeUnmoved.DeletePartialMatch(prometheus.Labels{"address": address})
	delete(f.unmovedSeries, address)
}

func (f *Facts) BridgeIncomingScanStarted() {
	f.bridgeScanned.WithLabelValues().Set(float64(time.Now().Unix()))
}

func (f *Facts) BridgeIncomingScanned(failed int) {
	f.bridgeScanned.WithLabelValues().Set(float64(time.Now().Unix()))
	f.bridgeScanFailed.WithLabelValues().Set(float64(failed))
}

func (f *Facts) AutodepositOldestDueAge(seconds float64) { f.oldestDue.Set(seconds) }

func (f *Facts) EarnInvariants(unscopedCurrent, postObserverDrift, legacyDrift int) {
	f.earnUnscopedCurrentSnapshots.Set(float64(unscopedCurrent))
	f.earnPrincipalDrift.WithLabelValues("post_observer").Set(float64(postObserverDrift))
	f.earnPrincipalDrift.WithLabelValues("legacy").Set(float64(legacyDrift))
}

func (f *Facts) SeedRetiredKeySeries(pubkeys ...string) {
	for _, pubkey := range pubkeys {
		f.retiredKeyTransactions.WithLabelValues(pubkey)
	}
}

func (f *Facts) RetiredKeyBalance(pubkey string, lamports uint64) {
	f.retiredKeyBalance.WithLabelValues(pubkey).Set(float64(lamports))
}

func (f *Facts) RetiredKeyTransactionsAdd(pubkey string, delta int) {
	if delta > 0 {
		f.retiredKeyTransactions.WithLabelValues(pubkey).Add(float64(delta))
	}
}

func (f *Facts) RetailLegacyPolicyUsersRemaining(count int) {
	f.retailLegacyPolicyUsers.WithLabelValues().Set(float64(count))
}

func (f *Facts) SeedFamilySeriesAtZero(families ...Family) {
	for _, family := range families {
		f.landed.WithLabelValues(string(family))
		f.inflight.WithLabelValues(string(family))
		f.progress.WithLabelValues(string(family))
	}
}
