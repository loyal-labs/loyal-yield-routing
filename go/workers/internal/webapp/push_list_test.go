package webapp

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

func testPushList(t *testing.T, wallets ...PushListWallet) []byte {
	t.Helper()
	raw, err := json.Marshal(PushList{
		Campaign: "test-campaign", Title: "Test title", Body: "Test body", Route: "/(tabs)/earn", MinVaultRaw: 1_000_000,
		Wallets: wallets,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestParsePushListRefusesUnclearLists(t *testing.T) {
	account := testEarnAccount(t)
	entry := PushListWallet{Wallet: account.Wallet.String(), Settings: account.Settings.String()}
	good := string(testPushList(t, entry))
	list, err := ParsePushList([]byte(good), LoyalMainnetBeta)
	if err != nil || list.Wallets[0].account != account {
		t.Fatalf("parsed = %+v, %v", list, err)
	}
	for name, raw := range map[string]string{
		"no wallets":       string(testPushList(t)),
		"repeated wallet":  string(testPushList(t, entry, entry)),
		"bad address":      strings.Replace(good, account.Settings.String(), "nope", 1),
		"no body":          strings.Replace(good, "Test body", "", 1),
		"no route":         strings.Replace(good, "/(tabs)/earn", "", 1),
		"no campaign":      strings.Replace(good, "test-campaign", "", 1),
		"no minimum":       strings.Replace(good, `"minVaultRaw":1000000`, `"minVaultRaw":0`, 1),
		"misspelled field": strings.Replace(good, `"minVaultRaw"`, `"minVault"`, 1),
		"two lists":        good + good,
	} {
		if _, err := ParsePushList([]byte(raw), LoyalMainnetBeta); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func pushListTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := joyTestPool(t)
	table, err := os.ReadFile("../../../../web/apps/web/src/lib/yield-optimization/migrations/0019_add_push_campaign_sends.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(table)); err != nil {
		t.Fatal(err)
	}
	return pool
}

// pushListFixture puts one account per case on a fake chain.
type pushListFixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	chain   map[solana.PublicKey]testChainAccount
	devices map[string]bool
	wallets []PushListWallet
}

func (f *pushListFixture) add(due bool, vaultRaw uint64, device bool) string {
	f.t.Helper()
	settings, wallet := solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()
	vault, _, err := squads.SmartAccountAddress(settings, earnprep.EarnVaultIndex)
	if err != nil {
		f.t.Fatal(err)
	}
	account := EarnAccount{Principal: Principal{Wallet: wallet, Settings: settings, SmartAccount: vault}, Vault: vault, Cluster: LoyalMainnetBeta}
	var seed uint64
	if due {
		seed = 1
		f.chain[testPolicyAddress(f.t, account, seed)] = testChainAccount{owner: squads.ProgramID, lamports: 3_000_000,
			data: encodeTestSquadsProgramPolicy(f.t, settings, seed, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, testRotationRules(f.t, account).autodeposit)}
	}
	f.chain[settings] = testChainAccount{owner: squads.ProgramID, lamports: 3_000_000, data: encodeTestSquadsSettings(f.t, wallet, &seed)}
	if vaultRaw > 0 {
		ata, data := testUSDCAccount(f.t, vault, vaultRaw)
		f.chain[ata] = testChainAccount{owner: solana.TokenProgramID, lamports: 2_039_280, data: data}
	}
	f.devices[wallet.String()] = device
	f.wallets = append(f.wallets, PushListWallet{Wallet: wallet.String(), Settings: settings.String()})
	return wallet.String()
}

func (f *pushListFixture) crons(push *WalletPush) (Crons, PushList) {
	f.t.Helper()
	push.subscriptions = func(_ context.Context, wallet string) ([]string, error) {
		if f.devices[wallet] {
			return []string{"sub-" + wallet}, nil
		}
		return nil, nil
	}
	list, err := ParsePushList(testPushList(f.t, f.wallets...), LoyalMainnetBeta)
	if err != nil {
		f.t.Fatal(err)
	}
	return NewCrons(f.pool, Earn{Chain: newMockAccountsChain(f.t, f.chain), Cluster: Mainnet, YieldDB: f.pool, CampaignPush: push}), list
}

func (f *pushListFixture) claims() (n int) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), `SELECT count(*) FROM loyal_yield.push_campaign_sends`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func newPushListFixture(t *testing.T) *pushListFixture {
	return &pushListFixture{t: t, pool: pushListTestPool(t), chain: map[solana.PublicKey]testChainAccount{}, devices: map[string]bool{}}
}

func TestPushListSendsOnlyWhatIsStillTrueAndOnlyOnce(t *testing.T) {
	f := newPushListFixture(t)
	const enough = 5_000_000
	first := f.add(true, enough, true)
	f.add(true, enough, true)
	f.add(false, enough, true) // updated since the list was made
	f.add(true, 999_999, true) // money already taken out
	f.add(true, 0, true)       // same
	f.add(true, enough, false) // no device
	unread := f.add(true, 0, true)
	delete(f.chain, solana.MustPublicKeyFromBase58(f.wallets[len(f.wallets)-1].Settings))
	f.add(true, enough, true) // the list names a wallet that does not own the account
	other := solana.NewWallet().PublicKey().String()
	f.wallets[len(f.wallets)-1].Wallet, f.devices[other] = other, true

	push, requests := oneSignalStub(t, reply{200, `{"id":"n-1"}`})
	crons, list := f.crons(push)

	check := func(name string, dryRun bool, limit, sent, claims int, want map[string]int) PushListSummary {
		t.Helper()
		summary, err := crons.PushList(t.Context(), list, limit, dryRun)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !maps.Equal(summary.Counts, want) || len(requests()) != sent || f.claims() != claims {
			t.Fatalf("%s: counts %v (want %v), %d requests (want %d), %d claims (want %d)", name, summary.Counts, want, len(requests()), sent, f.claims(), claims)
		}
		return summary
	}
	skipped := map[string]int{pushListUpdated: 1, pushListVaultLow: 2, pushListNoDevice: 1, pushListCheckFailed: 2}
	with := func(extra map[string]int) map[string]int {
		out := maps.Clone(skipped)
		maps.Copy(out, extra)
		return out
	}

	if dry := check("dry run", true, 0, 0, 0, with(map[string]int{pushListWouldSend: 2})); dry.NotRun != 0 || len(dry.Outcomes) != len(list.Wallets) {
		t.Fatalf("dry run = %+v", dry)
	}
	limited := check("limited", false, 1, 1, 1, map[string]int{pushListSent: 1})
	if limited.NotRun != len(list.Wallets)-1 || limited.Outcomes[0] != (PushListOutcome{Wallet: first, Status: pushListSent, NotificationID: "n-1"}) {
		t.Fatalf("limited run = %+v", limited)
	}
	full := check("the rest", false, 0, 2, 2, with(map[string]int{pushListAlreadySent: 1, pushListSent: 1}))
	check("again", false, 0, 2, 2, with(map[string]int{pushListAlreadySent: 2}))

	for _, outcome := range full.Outcomes {
		if (outcome.Wallet == unread || outcome.Wallet == other) && outcome.Status != pushListCheckFailed {
			t.Errorf("unverified account: %+v", outcome)
		}
	}
	body := requests()[0].body
	if body["android_channel_id"] != "chan-alerts" || body["delayed_option"] != nil ||
		body["headings"].(map[string]any)["en"] != "Test title" || body["contents"].(map[string]any)["en"] != "Test body" ||
		body["data"].(map[string]any)["route"] != "/(tabs)/earn" || body["idempotency_key"] != pushIdempotencyKey("list:test-campaign:"+first) {
		t.Errorf("request = %v", body)
	}
}

func TestPushListStopsAtTheFirstFailedSend(t *testing.T) {
	f := newPushListFixture(t)
	for range 3 {
		f.add(true, 5_000_000, true)
	}
	push, requests := oneSignalStub(t, reply{400, `{"errors":["bad"]}`}, reply{200, `{"id":""}`}, reply{200, `{"id":"n-3"}`})
	crons, list := f.crons(push)

	summary, err := crons.PushList(t.Context(), list, 0, false)
	if err == nil || summary.Counts[pushListFailed] != 1 || summary.NotRun != 2 || len(requests()) != 1 {
		t.Fatalf("first run = %+v, %v after %d requests", summary, err, len(requests()))
	}
	// The failed wallet keeps its claim: its push may have gone out.
	summary, err = crons.PushList(t.Context(), list, 0, false)
	if err != nil || !maps.Equal(summary.Counts, map[string]int{pushListAlreadySent: 1, pushListUndelivered: 1, pushListSent: 1}) {
		t.Fatalf("second run = %+v, %v", summary, err)
	}
}

func TestPushListRefusesASecondRun(t *testing.T) {
	f := newPushListFixture(t)
	f.add(true, 5_000_000, true)
	push, requests := oneSignalStub(t, reply{200, `{"id":"n-1"}`})
	crons, list := f.crons(push)
	acquired, err := withRunLock(t.Context(), f.pool, "push-list", func(ctx context.Context) error {
		if _, err := crons.PushList(ctx, list, 0, false); err != errCronRunning {
			t.Errorf("second run = %v", err)
		}
		return nil
	})
	if err != nil || !acquired || len(requests()) != 0 {
		t.Fatalf("lock = %v, %v, %d requests", acquired, err, len(requests()))
	}
}

func TestPushListSendsToLabelledPhonesOnlyWhenAsked(t *testing.T) {
	f := newPushListFixture(t)
	const enough = 5_000_000
	phone := f.add(true, enough, false)
	off := f.add(true, enough, true) // registered, but its labelled phone is unsubscribed
	unknown := f.add(true, enough, false)
	broken := f.add(true, enough, false)
	updated := f.add(false, enough, false)
	users := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Key test-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/apps/test-app/users/by/external_id/" + phone, "/apps/test-app/users/by/external_id/" + updated:
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"mail","type":"Email","enabled":true},{"id":"old","type":"AndroidPush","enabled":false},{"id":"new","type":"AndroidPush","enabled":true}]}`))
		case "/apps/test-app/users/by/external_id/" + off:
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"old","type":"iOSPush","enabled":false}]}`))
		case "/apps/test-app/users/by/external_id/" + broken:
			w.WriteHeader(http.StatusTooManyRequests)
		case "/apps/test-app/users/by/external_id/" + unknown:
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected lookup %s", r.URL.Path)
		}
	}))
	defer users.Close()
	push, requests := oneSignalStub(t, reply{200, `{"id":"n-1"}`})
	push.appsURL = users.URL + "/apps/"
	crons, list := f.crons(push)
	list.LabelledDevices = true

	want := map[string]int{pushListWouldSend: 1, pushListNoDevice: 2, pushListCheckFailed: 1, pushListUpdated: 1}
	summary, err := crons.PushList(t.Context(), list, 0, true)
	if err != nil || !maps.Equal(summary.Counts, want) || len(requests()) != 0 || f.claims() != 0 {
		t.Fatalf("dry run = %+v, %v", summary, err)
	}
	delete(want, pushListWouldSend)
	want[pushListSent] = 1
	summary, err = crons.PushList(t.Context(), list, 0, false)
	if err != nil || !maps.Equal(summary.Counts, want) || len(requests()) != 1 || f.claims() != 1 {
		t.Fatalf("run = %+v, %v", summary, err)
	}
	body := requests()[0].body
	if ids, _ := body["include_subscription_ids"].([]any); len(ids) != 1 || ids[0] != "new" ||
		body["data"].(map[string]any)["route"] != "/(tabs)/earn" || body["android_channel_id"] != "chan-alerts" {
		t.Errorf("request = %v", body)
	}
}
