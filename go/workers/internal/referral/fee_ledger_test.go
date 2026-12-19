package referral

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/solana-foundation/solana-go/v2"
)

func TestFeeCheckpointTime(t *testing.T) {
	for _, tc := range []struct {
		name       string
		firstError error
		failures   int
		cancel     bool
		wantCalls  int
		wantWait   time.Duration
		wantError  error
	}{
		{"history catches up", chain.ErrUnavailable, 2, false, 3, 3 * time.Second, nil},
		{"history stays unavailable", chain.ErrUnavailable, 5, false, 5, 15 * time.Second, chain.ErrUnavailable},
		{"no timestamp recorded", chain.ErrNotFound, 1, false, 1, 0, chain.ErrNotFound},
		{"cancel during backoff", chain.ErrUnavailable, 5, true, 1, time.Millisecond, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.cancel {
					time.AfterFunc(time.Millisecond, cancel)
				}
				start := time.Now()
				stamp := time.Unix(1795119734, 0)
				calls := 0
				at, err := feeCheckpointTime(ctx, 471467876, func(_ context.Context, slot uint64) (time.Time, error) {
					if slot != 471467876 {
						t.Fatalf("retried different slot %d", slot)
					}
					calls++
					if calls <= tc.failures {
						return time.Time{}, tc.firstError
					}
					return stamp, nil
				})
				if !errors.Is(err, tc.wantError) || calls != tc.wantCalls || time.Since(start) != tc.wantWait {
					t.Fatalf("got %v after %d calls and %s", err, calls, time.Since(start))
				}
				if err == nil && !at.Equal(stamp) {
					t.Fatalf("got block time %v, want %v", at, stamp)
				}
			})
		})
	}
}

func TestFeeLedgerKeepsInviteeInventorySeparate(t *testing.T) {
	dsn := os.Getenv("REFERRAL_FEE_LEDGER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh private referral_fee_ledger_test database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "referral_fee_ledger_test" || !strings.HasPrefix(cfg.ConnConfig.Host, "/tmp/") {
		t.Fatal("requires a disposable local socket database")
	}
	ctx := context.Background()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA loyal_yield")
	for _, name := range []string{"0129_referrals", "0146_referral_wallet_identities", "0147_referral_earn_max_capital", "0148_referral_earn_max_fee_lots"} {
		body, err := os.ReadFile("../../../../migrations/yield/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
	}
	store := NewStore(db, nil, nil)
	const inviter = "00000000-0000-0000-0000-000000000001"
	const friendA = "00000000-0000-0000-0000-000000000002"
	const friendB = "00000000-0000-0000-0000-000000000003"
	start := time.Unix(1000, 0)
	exec("INSERT INTO loyal_yield.referral_earn_max_program(launch_slot,launched_at) VALUES(100,$1)", start)
	for _, id := range []string{friendA, friendB} {
		exec("INSERT INTO loyal_yield.referral_bindings(referee_app_user_id,referee_wallet,referrer_app_user_id,source,referee_signed_up_at,bound_at) VALUES($1,$2,$3,'link',$4,$4)", id, "wallet"+id, inviter, start)
	}
	certify := func(ref string, shares uint64, sig solana.Signature) {
		t.Helper()
		event := earnmax.CapitalMovement{BoundWalletSigned: true, FreeAfter: shares, Events: []earnmax.CapitalEvent{{Kind: "deposit", LP: shares, UnixTime: 1050, NetAssetNumerator: "12000", NetAssetDenominator: 1}}}
		r := capitalReplay{At: start.Unix()}
		if err := r.apply(event, start); err != nil {
			t.Fatal(err)
		}
		if err := r.accrue(1300); err != nil {
			t.Fatal(err)
		}
		earned := "0"
		cert := CapitalReport{Coverage: "complete", Slot: 130, At: time.Unix(1300, 0), Earned: &earned}
		if err := store.storeCapital(ctx, ref, "wallet"+ref, "authority"+ref, cert, &r, []capitalFact{{sig, 105, time.Unix(1050, 0), event}}); err != nil {
			t.Fatal(err)
		}
	}
	certify(friendA, 250, solana.Signature{1})
	previous := feeState{Minted: 995, Accrued: 5, OpeningReserve: 5}
	body, _ := json.Marshal(previous)
	exec("INSERT INTO loyal_yield.referral_earn_max_fee_cursor(verified_slot,checked_slot,state) VALUES(100,100,$1)", body)
	block := []solana.Signature{{3}, {4}}
	assessment := feeEvent{FeePoint: FeePoint{Signature: block[1].String(), Slot: 110, Index: 1, At: time.Unix(1100, 0)}, kind: "strategy", fee: 7, supplyBefore: 1000, supplyAfter: 1007}
	harvest := feeEvent{FeePoint: FeePoint{Signature: solana.Signature{5}.String(), Slot: 115, Index: 0, At: time.Unix(1150, 0)}, kind: "harvest", minted: 12}
	observed := previous
	if err := observed.apply(assessment); err != nil {
		t.Fatal(err)
	}
	if err := observed.apply(harvest); err != nil {
		t.Fatal(err)
	}
	save := func(h feeEvent, dry bool) (FeeReport, error) {
		out := FeeReport{}
		err := store.applyFeeBatch(ctx, 100, 120, previous, observed, []feeEvent{assessment, h}, map[uint64][]solana.Signature{110: block}, dry, &out)
		return out, err
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	lots := func(ref string) int {
		return count("SELECT COALESCE(sum(amount_lp_raw),0)::integer FROM loyal_yield.referral_earn_max_fee_lots WHERE referee_app_user_id=$1", ref)
	}
	if _, err := save(harvest, true); err != nil {
		t.Fatal(err)
	}
	if n := count("SELECT count(*) FROM loyal_yield.referral_earn_max_fee_assessments"); n != 0 {
		t.Fatal("dry run wrote an assessment")
	}
	short := harvest
	short.minted--
	if _, err := save(short, false); err == nil {
		t.Fatal("accepted short treasury mint")
	}
	if n := count("SELECT count(*) FROM loyal_yield.referral_earn_max_fee_assessments"); n != 0 {
		t.Fatal("unreconciled assessment escaped rollback")
	}
	out, err := save(harvest, false)
	if err != nil || out.HeldWeights != 1 || out.Lots != 1 || lots(friendA) != 1 || lots(friendB) != 0 {
		t.Fatalf("partial coverage out=%+v err=%v", out, err)
	}
	if _, err := save(harvest, false); err == nil {
		t.Fatal("stale cursor accepted")
	}
	if _, n, err := store.retryFeeWeights(ctx); err != nil || n != 0 {
		t.Fatalf("premature backfill %d, %v", n, err)
	}
	certify(friendB, 500, solana.Signature{2})
	if tried, n, err := store.retryFeeWeights(ctx); err != nil || tried != 1 || n != 1 || lots(friendA) != 1 || lots(friendB) != 3 {
		t.Fatalf("backfill tried=%d lots=%d err=%v", tried, n, err)
	}
	if tried, n, err := store.retryFeeWeights(ctx); err != nil || tried != 0 || n != 0 {
		t.Fatalf("duplicate backfill %d %d %v", tried, n, err)
	}
	var frac string
	if err := db.QueryRow(ctx, "SELECT remainder FROM loyal_yield.referral_earn_max_fee_remainders WHERE referee_app_user_id=$1", friendA).Scan(&frac); err != nil || frac != "3/4" {
		t.Fatalf("friend A carry = %q %v", frac, err)
	}
	whole, rest, err := earnedFeeShares(frac, 1, 1, 4)
	if err != nil || whole.Int64() != 1 || rest != "0" {
		t.Fatalf("carry lost: %s %s %v", whole, rest, err)
	}
}

type fakeRetryRow struct {
	values []any
	err    error
}

func assignScanDest(dest, src any) error {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Ptr || dv.IsNil() {
		return fmt.Errorf("scan dest must be non-nil pointer, got %T", dest)
	}
	elem := dv.Elem()
	if src == nil {
		elem.Set(reflect.Zero(elem.Type()))
		return nil
	}
	sv := reflect.ValueOf(src)
	if sv.Type().AssignableTo(elem.Type()) {
		elem.Set(sv)
		return nil
	}
	return fmt.Errorf("cannot assign %T to %T", src, dest)
}

func (r fakeRetryRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("scan dest count %d != values count %d", len(dest), len(r.values))
	}
	for i := range dest {
		if err := assignScanDest(dest[i], r.values[i]); err != nil {
			return err
		}
	}
	return nil
}

type fakeRetryRows struct {
	rows [][]any
	idx  int
}

func (r *fakeRetryRows) Close()                                       {}
func (r *fakeRetryRows) Err() error                                   { return nil }
func (r *fakeRetryRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRetryRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRetryRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeRetryRows) Scan(dest ...any) error {
	return fakeRetryRow{values: r.rows[r.idx-1]}.Scan(dest...)
}
func (r *fakeRetryRows) Values() ([]any, error) { return r.rows[r.idx-1], nil }
func (r *fakeRetryRows) RawValues() [][]byte    { return nil }
func (r *fakeRetryRows) Conn() *pgx.Conn        { return nil }

type fakeRetryTx struct {
	pgx.Tx
	start            time.Time
	assessmentBlock  []string
	assessmentSig    string
	harvestSig       string
	harvestSlot      uint64
	harvestTreasury  *string
	referee, inviter string
	replayJSON       []byte
	factSig          string
	factJSON         []byte
	retryQuerySQL    string
	lotTreasuries    []string
}

func (f *fakeRetryTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "INSERT INTO loyal_yield.referral_earn_max_fee_lots"):
		if len(args) >= 9 {
			if treasury, ok := args[8].(string); ok {
				f.lotTreasuries = append(f.lotTreasuries, treasury)
			}
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(sql, "UPDATE loyal_yield.referral_earn_max_fee_weights"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
}

func (f *fakeRetryTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "FROM loyal_yield.referral_earn_max_fee_weights w"):
		f.retryQuerySQL = sql
		harvestSig := f.harvestSig
		harvestSlot := f.harvestSlot
		row := []any{
			f.assessmentSig,
			uint64(110),
			1,
			time.Unix(1100, 0),
			"7",
			"1000",
			f.assessmentBlock,
			f.referee,
			f.inviter,
			&harvestSig,
			&harvestSlot,
		}
		if strings.Contains(sql, "treasury_lp_account") {
			row = append(row, f.harvestTreasury)
		}
		return &fakeRetryRows{rows: [][]any{row}}, nil
	case strings.Contains(sql, "FROM loyal_yield.referral_earn_max_capital_facts"):
		return &fakeRetryRows{rows: [][]any{{uint64(105), f.factSig, f.factJSON}}}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (f *fakeRetryTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "FROM loyal_yield.referral_earn_max_program"):
		return fakeRetryRow{values: []any{uint64(100), f.start}}
	case strings.Contains(sql, "FROM loyal_yield.referral_bindings b LEFT JOIN"):
		auth := "authority" + f.referee
		throughSlot := uint64(130)
		throughAt := time.Unix(1300, 0)
		return fakeRetryRow{values: []any{
			f.referee,
			f.inviter,
			f.start,
			&auth,
			&throughSlot,
			&throughAt,
			f.replayJSON,
			(*uint64)(nil),
			[]byte(nil),
			false,
		}}
	case strings.Contains(sql, "FROM loyal_yield.referral_bindings b"):
		return fakeRetryRow{values: []any{f.inviter, false}}
	case strings.Contains(sql, "FROM loyal_yield.referral_earn_max_fee_remainders"):
		return fakeRetryRow{err: pgx.ErrNoRows}
	default:
		return fakeRetryRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func TestRetryFeeWeightsPreservesLegacyHarvestTreasury(t *testing.T) {
	legacyTreasury, err := feeTreasuryFor(legacyFeeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	currentTreasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	if legacyTreasury == currentTreasury {
		t.Fatal("legacy and current fee treasuries must differ")
	}

	start := time.Unix(1000, 0)
	event := earnmax.CapitalMovement{
		BoundWalletSigned: true,
		FreeAfter:         500,
		Events: []earnmax.CapitalEvent{{
			Kind:                "deposit",
			LP:                  500,
			UnixTime:            1050,
			NetAssetNumerator:   "12000",
			NetAssetDenominator: 1,
		}},
	}
	replay := capitalReplay{At: start.Unix()}
	if err := replay.apply(event, start); err != nil {
		t.Fatal(err)
	}
	if err := replay.accrue(1300); err != nil {
		t.Fatal(err)
	}
	replayJSON, err := json.Marshal(&replay)
	if err != nil {
		t.Fatal(err)
	}
	factJSON, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	block := []solana.Signature{{3}, {4}}
	legacyStr := legacyTreasury.String()
	newFakeTx := func(treasury *string) *fakeRetryTx {
		return &fakeRetryTx{
			start:           start,
			assessmentBlock: []string{block[0].String(), block[1].String()},
			assessmentSig:   block[1].String(),
			harvestSig:      solana.Signature{5}.String(),
			harvestSlot:     115,
			harvestTreasury: treasury,
			referee:         "00000000-0000-0000-0000-000000000003",
			inviter:         "00000000-0000-0000-0000-000000000001",
			replayJSON:      replayJSON,
			factSig:         solana.Signature{2}.String(),
			factJSON:        factJSON,
		}
	}

	// Delayed retry for a pre-rotation BAqg harvest must write the legacy BAqg treasury ATA, not J4dw.
	tx := newFakeTx(&legacyStr)
	tried, lots, err := retryFeeWeightsTx(context.Background(), tx)
	if err != nil {
		t.Fatalf("retryFeeWeightsTx failed: %v", err)
	}
	if tried != 1 || lots != 1 {
		t.Fatalf("tried=%d lots=%d, want 1, 1", tried, lots)
	}
	if !strings.Contains(tx.retryQuerySQL, "h.treasury_lp_account") {
		t.Fatalf("retryFeeWeights query missing h.treasury_lp_account: %s", tx.retryQuerySQL)
	}
	if len(tx.lotTreasuries) != 1 || tx.lotTreasuries[0] != legacyTreasury.String() {
		t.Fatalf("realized lot treasury = %v, want legacy BAqg ATA %s (not J4dw %s)", tx.lotTreasuries, legacyTreasury, currentTreasury)
	}

	// Missing or malformed treasury_lp_account on a harvested assessment must fail closed.
	for _, tc := range []struct {
		name     string
		treasury *string
	}{
		{name: "nil treasury", treasury: nil},
		{name: "empty treasury", treasury: new(string)},
		{name: "malformed treasury", treasury: func() *string { s := "not-base58"; return &s }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badTx := newFakeTx(tc.treasury)
			if _, _, err := retryFeeWeightsTx(context.Background(), badTx); err == nil {
				t.Fatalf("expected error for %s, got nil (lots written: %v)", tc.name, badTx.lotTreasuries)
			}
			if len(badTx.lotTreasuries) != 0 {
				t.Fatalf("wrote lots %v despite invalid harvest treasury", badTx.lotTreasuries)
			}
		})
	}
}
