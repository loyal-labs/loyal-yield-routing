package webapp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
)

const sweptUSDC = 250_000_000

func testUSDCAccount(t *testing.T, holder solana.PublicKey, amount uint64) (solana.PublicKey, []byte) {
	t.Helper()
	ata, err := spl.AssociatedTokenAddress(holder, mainnetUSDCMint, solana.TokenProgramID)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, tokenAccountDataLen)
	copy(data, mainnetUSDCMint[:])
	copy(data[32:], holder[:])
	binary.LittleEndian.PutUint64(data[64:], amount)
	data[108] = 1
	return ata, data
}

func vaultRoutes(t *testing.T, account EarnAccount, amount uint64) earnRoutes {
	t.Helper()
	ata, data := testUSDCAccount(t, account.Vault, amount)
	return earnRoutes{Earn: Earn{Cluster: Mainnet, Chain: newMockAccountsChain(t, map[solana.PublicKey]testChainAccount{
		ata: {owner: solana.TokenProgramID, lamports: 2_039_280, data: data}})}}
}

func TestIdleVaultShowsMoneyWithoutAPosition(t *testing.T) {
	account := testEarnAccount(t)
	idle, err := vaultRoutes(t, account, sweptUSDC).idleVault(t.Context(), account)
	if err != nil {
		t.Fatal(err)
	}
	shown, err := serializeEarnPosition(*idle.position(account), nil, nil, idle, account.Cluster)
	if err != nil {
		t.Fatal(err)
	}
	ata, _ := testUSDCAccount(t, account.Vault, 0)
	if shown.CurrentTotalAmountRaw != "250000000" || shown.Status != "active" || len(shown.Holdings) != 1 ||
		shown.Holdings[0].Kind != "idle" || shown.Holdings[0].SourceID != "idle:"+ata.String() {
		t.Fatalf("shown position = %+v", shown)
	}

	// What a full exit may leave behind must not bring a closed position back.
	dust, err := vaultRoutes(t, account, finalExitIdleDustToleranceRaw-1).idleVault(t.Context(), account)
	if err != nil || dust.position(account) != nil {
		t.Fatalf("dust shows as a position: %+v, %v", dust, err)
	}
}

type noPolicies struct{ inactive bool }

func (noPolicies) activePolicyPair(context.Context, EarnAccount) (*RoutePolicyPair, error) {
	return nil, nil
}
func (p noPolicies) inactivePolicy(context.Context, EarnAccount) (bool, error) {
	return p.inactive, nil
}

func TestIdleWithdrawalNeedsNoPolicy(t *testing.T) {
	account := testEarnAccount(t)
	ata, data := testUSDCAccount(t, account.Vault, sweptUSDC)
	deps := wprepDeps{Chain: wprepTestChain{accounts: map[solana.PublicKey]*chain.Account{
		ata: {Key: ata, Owner: solana.TokenProgramID, Lamports: 2_039_280, Data: data}}}}
	prepare := func(body string) (*EarnWithdrawPrepareResponse, error) {
		return wprepPrepare(t.Context(), noPolicies{inactive: true}, deps, account, rotationTestRouter, []byte(body))
	}

	response, err := prepare(`{"amountRaw":"max","sourceId":"idle:` + ata.String() + `"}`)
	if err != nil {
		t.Fatal(err)
	}
	wire := response.PreparedWithdraw
	if wire.AmountRaw != "250000000" || len(wire.WithdrawSteps) != 1 || wire.Prepared.Payer != account.Wallet.String() {
		t.Fatalf("prepared = %+v", wire)
	}

	// The client sends this metadata back to the confirm route unchanged.
	raw, err := json.Marshal(wire.WithdrawSteps[0].Persistence)
	if err != nil {
		t.Fatal(err)
	}
	var echoed map[string]any
	if err := json.Unmarshal(raw, &echoed); err != nil {
		t.Fatal(err)
	}
	echoed["smartAccountAddress"] = account.Vault.String()
	echoed["withdrawalSignature"] = solana.Signature{1}.String()
	echoed["confirmedSlot"] = "100"
	if raw, err = json.Marshal(echoed); err != nil {
		t.Fatal(err)
	}
	confirm, err := parseWithdrawConfirmBody(raw)
	if err != nil {
		t.Fatalf("confirm body: %v", err)
	}
	canonical, err := createWithdrawCanonicalInput(confirm)
	if err != nil {
		t.Fatalf("confirm refuses the prepared metadata: %v", err)
	}
	if canonical.SourceType != "idle" || canonical.WithdrawnAmountRaw.Cmp(big.NewInt(sweptUSDC)) != 0 {
		t.Fatalf("confirmed = %+v", canonical)
	}

	for body, code := range map[string]string{
		`{"amountRaw":"504060206","sourceId":"idle:` + ata.String() + `"}`: "earn_withdraw_amount_exceeds_source",
		`{"amountRaw":"max","sourceId":"reserve:` + ata.String() + `"}`:    "earn_policy_inactive",
		`{"amountRaw":"1","mode":"partial"}`:                               "earn_policy_inactive",
	} {
		if _, err := prepare(body); refusalCode(err) != code {
			t.Errorf("%s: %v, want %s", body, err, code)
		}
	}
}

func TestIdleReturnOffer(t *testing.T) {
	account := testEarnAccount(t)
	idle := idleVault{{Mint: mainnetUSDCMint.String(), AmountRaw: sweptUSDC}}
	for name, tc := range map[string]struct {
		idle                       idleVault
		hasPosition, autodepositOn bool
		want                       *EarnIdleReturn
	}{
		"left Earn":           {idle, false, false, &EarnIdleReturn{"250000000", true}},
		"still in Earn":       {idle, true, false, &EarnIdleReturn{"250000000", false}},
		"Autodeposit is on":   {idle, false, true, nil},
		"nothing in vault":    {nil, false, false, nil},
		"only another stable": {idleVault{{Mint: "another", AmountRaw: 1_000_000}}, false, false, nil},
	} {
		got := tc.idle.returnOffer(account, tc.hasPosition, tc.autodepositOn)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: offer = %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestRotationReturnsIdleUSDCOnlyToItsOwnerChoice(t *testing.T) {
	dsn := os.Getenv("EARN_OBSERVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EARN_OBSERVER_TEST_DATABASE_URL to a disposable local database")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || !strings.HasPrefix(cfg.Database, "earn_observer_test") {
		t.Fatal("requires a disposable local earn_observer_test database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	ata, data := testUSDCAccount(t, account.Vault, sweptUSDC)
	leftover := installedPolicy{1, retiredCompromisedRouterSigner, rules.autodeposit}
	const removed, updated, returned = "remove_retired", "update_autodeposit", "return_idle"

	for name, tc := range map[string]struct {
		position, autodeposit, choice string
		want                          []string
	}{
		"left Earn":                       {"closed", "", "", []string{removed, returned}},
		"left Earn, keeps it":             {"closed", "", idleUSDCKeep, []string{removed}},
		"in Earn":                         {"active", "", "", []string{removed}},
		"in Earn, asks for it":            {"active", "", idleUSDCReturn, []string{removed, returned}},
		"Autodeposit on":                  {"closed", "active", "", []string{updated}},
		"Autodeposit on, asks for it":     {"closed", "active", idleUSDCReturn, []string{updated}},
		"Autodeposit paused by the owner": {"closed", "paused", "", []string{updated, returned}},
	} {
		if _, err := pool.Exec(ctx, `
DROP SCHEMA IF EXISTS loyal_yield CASCADE;
CREATE SCHEMA loyal_yield;
CREATE TABLE loyal_yield.balance_sweep_targets (
    wallet TEXT, settings TEXT, vault_index SMALLINT, policy_account TEXT, chain_status TEXT, desired_active BOOLEAN);
CREATE TABLE loyal_yield.user_yield_positions (
    wallet_address TEXT, settings TEXT, vault_index SMALLINT, status TEXT);`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.user_yield_positions VALUES ($1, $2, $3, $4), ('another wallet', $2, $3, 'active')`,
			account.Wallet.String(), account.Settings.String(), int16(earnprep.EarnVaultIndex), tc.position); err != nil {
			t.Fatal(err)
		}
		if tc.autodeposit != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.balance_sweep_targets VALUES ($1, $2, $3, $4, 'active', $5)`,
				account.Wallet.String(), account.Settings.String(), int16(earnprep.EarnVaultIndex),
				testPolicyAddress(t, account, 1).String(), tc.autodeposit == "active"); err != nil {
				t.Fatal(err)
			}
		}
		routes := rotationRoutesWith(t, account, map[solana.PublicKey]testChainAccount{ata: {owner: solana.TokenProgramID, lamports: 2_039_280, data: data}}, leftover)
		routes.YieldDB = pool
		response, err := routes.prepareEarnPolicyRotation(ctx, account, tc.choice)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if stages := rotationStages(response); !slices.Equal(stages, tc.want) {
			t.Errorf("%s: stages = %v, want %v", name, stages, tc.want)
		}
	}

	// The update still goes through when the balance cannot be checked, unless
	// the owner asked for the money.
	routes := rotationRoutes(t, account, 0, leftover)
	if tx, err := routes.rotationIdleReturn(ctx, account, ""); tx != nil || err != nil {
		t.Errorf("unchecked balance: %+v, %v", tx, err)
	}
	if _, err := routes.rotationIdleReturn(ctx, account, idleUSDCReturn); refusalCode(err) != "idle_return_unavailable" {
		t.Errorf("unchecked balance the owner asked for: %v", err)
	}
}
