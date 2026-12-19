package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
)

type stubRetiredKeyChain struct {
	slot        uint64
	balances    map[solana.PublicKey]uint64
	history     map[solana.PublicKey][]chain.Signed
	accountsErr error
	historyErr  map[solana.PublicKey]error
	historyCall int
}

func (s *stubRetiredKeyChain) Accounts(_ context.Context, keys []solana.PublicKey, _ rpc.CommitmentType, _ uint64) (uint64, []*chain.Account, error) {
	if s.accountsErr != nil {
		return 0, nil, s.accountsErr
	}
	out := make([]*chain.Account, len(keys))
	for i, k := range keys {
		if lamports, ok := s.balances[k]; ok {
			out[i] = &chain.Account{Key: k, Lamports: lamports}
		}
	}
	slot := s.slot
	if slot == 0 {
		slot = 100
	}
	return slot, out, nil
}

func (s *stubRetiredKeyChain) History(_ context.Context, address solana.PublicKey, limit int, before solana.Signature, _ rpc.CommitmentType, _ uint64) ([]chain.Signed, error) {
	s.historyCall++
	if err := s.historyErr[address]; err != nil {
		return nil, err
	}
	rows := s.history[address]
	if !before.IsZero() {
		found := false
		for i, row := range rows {
			if row.Signature == before {
				rows = rows[i+1:]
				found = true
				break
			}
		}
		if !found {
			return nil, nil
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return append([]chain.Signed(nil), rows...), nil
}

func gatherMetricValues(t *testing.T, reg *prometheus.Registry, name string) map[string]float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	out := map[string]float64{}
	for _, mf := range families {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			label := ""
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "pubkey" {
					label = lp.GetValue()
				}
			}
			switch mf.GetType() {
			case dto.MetricType_GAUGE:
				out[label] = m.GetGauge().GetValue()
			case dto.MetricType_COUNTER:
				out[label] = m.GetCounter().GetValue()
			}
		}
	}
	return out
}

func TestRetiredKeyMonitorRegistersAndEmitsPrometheusMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)

	k62 := earnprep.RetiredCompromisedRouterSigner
	kBA := earnprep.CompromisedLegacyAuthority
	oldSig := solana.Signature{1}
	newSig1 := solana.Signature{2}
	newSig2 := solana.Signature{3}

	stub := &stubRetiredKeyChain{
		balances: map[solana.PublicKey]uint64{
			k62: 0,
			kBA: 5000,
		},
		history: map[solana.PublicKey][]chain.Signed{
			k62: {{Signature: oldSig, Slot: 100}},
			kBA: {},
		},
	}
	legacyUsers := 42
	mon := newRetiredKeyMonitor(stub, func(_ context.Context, _ []string) (int, error) {
		return legacyUsers, nil
	}, facts, retiredMonitoredKeys, time.Minute)

	// Poll 1: seeds signature watermarks without counting pre-incident history; emits balances & legacy user count.
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	balances := gatherMetricValues(t, reg, "loyal_retired_key_balance_lamports")
	if balances[k62.String()] != 0 || balances[kBA.String()] != 5000 {
		t.Fatalf("poll 1 balances = %v, want 62JLk=0 BAqg=5000", balances)
	}
	txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total")
	if txs[k62.String()] != 0 || txs[kBA.String()] != 0 {
		t.Fatalf("poll 1 tx counters = %v, want both seeded at 0", txs)
	}
	legacy := gatherMetricValues(t, reg, "loyal_retail_legacy_policy_users_remaining")
	if legacy[""] != 42 {
		t.Fatalf("poll 1 legacy users = %v, want 42", legacy)
	}

	// Poll 2: 62JLk receives lamports + 2 new txs; BAqg receives 1 new tx; legacy users drop to 10.
	stub.balances[k62] = 1_500_000
	stub.history[k62] = []chain.Signed{
		{Signature: newSig2, Slot: 102},
		{Signature: newSig1, Slot: 101},
		{Signature: oldSig, Slot: 100},
	}
	stub.history[kBA] = []chain.Signed{
		{Signature: newSig1, Slot: 103},
	}
	legacyUsers = 10

	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	balances = gatherMetricValues(t, reg, "loyal_retired_key_balance_lamports")
	if balances[k62.String()] != 1_500_000 {
		t.Fatalf("poll 2 62JLk balance = %v, want 1500000", balances)
	}
	txs = gatherMetricValues(t, reg, "loyal_retired_key_transactions_total")
	if txs[k62.String()] != 2 || txs[kBA.String()] != 1 {
		t.Fatalf("poll 2 tx counters = %v, want 62JLk=2 BAqg=1", txs)
	}
	legacy = gatherMetricValues(t, reg, "loyal_retail_legacy_policy_users_remaining")
	if legacy[""] != 10 {
		t.Fatalf("poll 2 legacy users = %v, want 10", legacy)
	}
}

func TestRetiredKeyMonitorInitialRPCFailureRecovery(t *testing.T) {
	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)
	k62 := earnprep.RetiredCompromisedRouterSigner

	oldSig := solana.Signature{1}
	attackSig := solana.Signature{2}
	laterSig := solana.Signature{3}

	stub := &stubRetiredKeyChain{
		accountsErr: errors.New("rpc timeout"),
		historyErr:  map[solana.PublicKey]error{k62: errors.New("rpc timeout")},
		balances:    map[solana.PublicKey]uint64{k62: 0},
		history:     map[solana.PublicKey][]chain.Signed{},
	}
	mon := newRetiredKeyMonitor(stub, nil, facts, []solana.PublicKey{k62}, time.Minute)
	start := mon.startedAt

	// Poll 1: initial baseline RPC fails; cursor must remain uninitialized.
	if err := mon.poll(context.Background()); err == nil {
		t.Fatal("poll 1 unexpectedly succeeded despite RPC outage")
	}
	if mon.cursors[k62].initialized {
		t.Fatal("cursor must remain uninitialized after failed baseline RPC")
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 0 {
		t.Fatalf("poll 1 tx count = %v, want 0", txs)
	}

	// Poll 2: RPC recovers; one pre-startup tx and one post-startup tx exist.
	// Post-startup transaction MUST be counted on recovery; pre-startup tx MUST NOT.
	preTime := start.Add(-10 * time.Minute)
	postTime := start.Add(5 * time.Second)
	stub.accountsErr = nil
	stub.historyErr = nil
	stub.history[k62] = []chain.Signed{
		{Signature: attackSig, Slot: 105, BlockTime: &postTime},
		{Signature: oldSig, Slot: 100, BlockTime: &preTime},
	}
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	if !mon.cursors[k62].initialized || mon.cursors[k62].highWaterSlot != 105 {
		t.Fatalf("unexpected cursor after recovery: %+v", mon.cursors[k62])
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 1 {
		t.Fatalf("poll 2 tx count = %v, want 1 (post-startup tx counted, pre-startup ignored)", txs)
	}

	// Poll 3: unchanged history must not double-count; subsequent tx at slot 106 increments by 1.
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 1 {
		t.Fatalf("poll 3 tx count = %v, want 1", txs)
	}
	stub.history[k62] = append([]chain.Signed{{Signature: laterSig, Slot: 106, BlockTime: &postTime}}, stub.history[k62]...)
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 4: %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 2 {
		t.Fatalf("poll 4 tx count = %v, want 2", txs)
	}
}

func TestRetiredKeyMonitorSlotRollbackNoFalsePositives(t *testing.T) {
	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)
	k62 := earnprep.RetiredCompromisedRouterSigner

	sig9 := solana.Signature{9}
	sig10 := solana.Signature{10}
	sig10b := solana.Signature{11}

	stub := &stubRetiredKeyChain{
		balances: map[solana.PublicKey]uint64{k62: 0},
		history: map[solana.PublicKey][]chain.Signed{
			k62: {
				{Signature: sig10, Slot: 10},
				{Signature: sig9, Slot: 9},
			},
		},
	}
	mon := newRetiredKeyMonitor(stub, nil, facts, []solana.PublicKey{k62}, time.Minute)

	// Poll 1: baseline at slot 10.
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	// Poll 2: stale RPC rolls back to slot 9 (10 -> 9).
	stub.history[k62] = []chain.Signed{{Signature: sig9, Slot: 9}}
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 2 (rollback to 9): %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 0 {
		t.Fatalf("rollback to slot 9 falsely counted transactions: %v", txs)
	}
	// Poll 3: RPC returns to slot 10 (9 -> 10). Must NOT treat sig10 as new!
	stub.history[k62] = []chain.Signed{
		{Signature: sig10, Slot: 10},
		{Signature: sig9, Slot: 9},
	}
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 3 (return to 10): %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 0 {
		t.Fatalf("return to slot 10 falsely counted sig10 as new: %v", txs)
	}
	// Poll 4: genuinely new signature in same slot 10 IS counted once.
	stub.history[k62] = []chain.Signed{
		{Signature: sig10b, Slot: 10},
		{Signature: sig10, Slot: 10},
		{Signature: sig9, Slot: 9},
	}
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 4 (new sig at slot 10): %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 1 {
		t.Fatalf("poll 4 tx count = %v, want 1", txs)
	}
}

func TestRetiredKeyMonitorBurstPaginationCountsAll21Signatures(t *testing.T) {
	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)
	k62 := earnprep.RetiredCompromisedRouterSigner

	oldSig := solana.Signature{250}
	stub := &stubRetiredKeyChain{
		balances: map[solana.PublicKey]uint64{k62: 0},
		history: map[solana.PublicKey][]chain.Signed{
			k62: {{Signature: oldSig, Slot: 100}},
		},
	}
	mon := newRetiredKeyMonitor(stub, nil, facts, []solana.PublicKey{k62}, time.Minute)
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 1: %v", err)
	}

	// Build a 21-signature burst (> retiredKeyHistoryLimit=20), newest first.
	burst := make([]chain.Signed, 0, 22)
	for i := 21; i >= 1; i-- {
		var sig solana.Signature
		sig[0] = byte(i)
		burst = append(burst, chain.Signed{Signature: sig, Slot: uint64(100 + i)})
	}
	burst = append(burst, chain.Signed{Signature: oldSig, Slot: 100})
	stub.history[k62] = burst
	stub.historyCall = 0

	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 2 (21-sig burst): %v", err)
	}
	if stub.historyCall < 2 {
		t.Fatalf("expected >= 2 paginated History calls for 21-sig burst, got %d", stub.historyCall)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 21 {
		t.Fatalf("poll 2 tx count = %v, want 21/21", txs)
	}

	// Subsequent poll with unchanged burst must add 0.
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if txs := gatherMetricValues(t, reg, "loyal_retired_key_transactions_total"); txs[k62.String()] != 21 {
		t.Fatalf("poll 3 tx count = %v, want 21", txs)
	}
}

func TestRetailLegacyPolicyUsersAbsentBeforeFirstSuccessfulQuery(t *testing.T) {
	reg := prometheus.NewRegistry()
	facts := engine.NewFacts(reg)
	k62 := earnprep.RetiredCompromisedRouterSigner

	// Before any poll runs, metric must be absent (NOT published as 0).
	if got := gatherMetricValues(t, reg, "loyal_retail_legacy_policy_users_remaining"); len(got) != 0 {
		t.Fatalf("before first query, loyal_retail_legacy_policy_users_remaining = %v, want absent", got)
	}

	stub := &stubRetiredKeyChain{
		balances: map[solana.PublicKey]uint64{k62: 0},
		history:  map[solana.PublicKey][]chain.Signed{k62: {}},
	}
	dbErr := errors.New("db unavailable")
	dbCount := 0
	mon := newRetiredKeyMonitor(stub, func(_ context.Context, _ []string) (int, error) {
		return dbCount, dbErr
	}, facts, []solana.PublicKey{k62}, time.Minute)

	// Poll 1: DB query fails -> metric must STILL be absent.
	if err := mon.poll(context.Background()); err == nil {
		t.Fatal("expected DB error from poll 1")
	}
	if got := gatherMetricValues(t, reg, "loyal_retail_legacy_policy_users_remaining"); len(got) != 0 {
		t.Fatalf("after failed DB query, loyal_retail_legacy_policy_users_remaining = %v, want absent", got)
	}

	// Poll 2: DB query succeeds with 0 -> NOW metric is emitted at 0.
	dbErr = nil
	dbCount = 0
	if err := mon.poll(context.Background()); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	got := gatherMetricValues(t, reg, "loyal_retail_legacy_policy_users_remaining")
	val, ok := got[""]
	if !ok || val != 0 {
		t.Fatalf("after successful DB query, loyal_retail_legacy_policy_users_remaining = %v, want 0", got)
	}
}
