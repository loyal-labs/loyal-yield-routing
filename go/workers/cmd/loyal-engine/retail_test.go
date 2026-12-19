package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/backyard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/mr-tron/base58"
	"github.com/prometheus/client_golang/prometheus"
)

func retailKeyMaterialForTest(seed []byte) string {
	key := ed25519.NewKeyFromSeed(seed)
	values := make([]int, len(key))
	for i, value := range key {
		values[i] = int(value)
	}
	encoded, _ := json.Marshal(values)
	return string(encoded)
}

// setCredential stands in for systemd's LoadCredentialEncrypted= directory.
func setCredential(t *testing.T, name, value string) {
	t.Helper()
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		dir = t.TempDir()
		t.Setenv("CREDENTIALS_DIRECTORY", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func configureRetailForTest(t *testing.T) {
	t.Helper()
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	for name, value := range map[string]string{
		"RETAIL_MODE": "active", "RETAIL_TIMESCALE_SCHEMA": "kamino", "RETAIL_CROSS_MINT_ENABLED": "false", "EARN_ROUTER_ENABLE_CROSS_MINT_JUPITER": "false",
	} {
		t.Setenv(name, value)
	}
	for name, value := range map[string]string{
		"RETAIL_DATABASE_URL": "postgresql://test:test-secret@db.invalid/yield", "RETAIL_TIMESCALE_DATABASE_URL": "postgresql://test:test-secret@db.invalid/market", "RETAIL_SOLANA_RPC_URL": "https://rpc.invalid/?api-key=test-secret", "RETAIL_JUPITER_API_KEY": "test-secret",
	} {
		setCredential(t, name, value)
	}
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 41
	key := retailKeyMaterialForTest(seed)
	setCredential(t, "RETAIL_DELEGATE_KEYPAIR", key)
	setCredential(t, "RETAIL_FEE_PAYER_KEYPAIR", key)
}

// setRetailInput writes credentials to the credential directory and
// everything else to the environment, as the systemd unit does.
func setRetailInput(t *testing.T, name, value string) {
	t.Helper()
	switch name {
	case "RETAIL_DATABASE_URL", "RETAIL_TIMESCALE_DATABASE_URL", "RETAIL_SOLANA_RPC_URL", "RETAIL_JUPITER_API_KEY", "RETAIL_DELEGATE_KEYPAIR", "RETAIL_FEE_PAYER_KEYPAIR", "RETAIL_LOOKUP_MANAGER_KEYPAIR":
		setCredential(t, name, value)
	default:
		t.Setenv(name, value)
	}
}

func TestRetailConfigurationDoesNotStartWritersByDefault(t *testing.T) {
	configureRetailForTest(t)
	owner := "worker:retail:test:sha-" + strings.Repeat("a", 40)
	for _, mode := range []string{"", "shadow", "publish"} {
		t.Run("mode-"+mode, func(t *testing.T) {
			t.Setenv("RETAIL_MODE", mode)
			err := runRetail(context.Background(), owner, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "RETAIL_MODE") {
				t.Fatalf("unapproved writer mode reached initialization: %v", err)
			}
		})
	}
	t.Setenv("EARN_ROUTER_ENABLE_CROSS_MINT_JUPITER", "true")
	if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "RETAIL_CROSS_MINT_ENABLED") {
		t.Fatalf("legacy flag granted fresh cross-mint authority: %v", err)
	}
}

func TestRetailCrossMintRequiresScopedAuthorityAndBoundedEconomics(t *testing.T) {
	configureRetailForTest(t)
	t.Setenv("RETAIL_CROSS_MINT_ENABLED", "true")
	t.Setenv("RETAIL_CROSS_MINT_MAX_SLIPPAGE_BPS", "75")
	t.Setenv("RETAIL_CROSS_MINT_MAX_VALUE_LOSS_BPS", "25")
	cfg, err := loadRetailConfig()
	if err != nil || !cfg.crossMintEnabled || !cfg.fleetConfig().CrossMintEnabled || cfg.crossMintMaxSlippageBPS != 75 || cfg.crossMintMaxValueLossBPS != 25 {
		t.Fatalf("scoped planner/controller economics drifted: %v", err)
	}
	for _, test := range []struct{ name, value string }{
		{"RETAIL_CROSS_MINT_MAX_SLIPPAGE_BPS", "0"},
		{"RETAIL_CROSS_MINT_MAX_VALUE_LOSS_BPS", "1001"},
		{"RETAIL_CROSS_MINT_MAX_SLIPPAGE_BPS", "65536"},
		{"RETAIL_JUPITER_BUILD_URL", "http://provider.invalid/test-secret"},
		{"RETAIL_JUPITER_BUILD_URL", "https://test-secret@provider.invalid/build"},
	} {
		t.Run(test.name+test.value, func(t *testing.T) {
			t.Setenv(test.name, test.value)
			if _, err := loadRetailConfig(); err == nil || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("unsafe cross-mint configuration accepted or leaked: %v", err)
			}
		})
	}
}

func TestRetailConfigurationIsScopedBoundedAndSecretSafe(t *testing.T) {
	configureRetailForTest(t)
	if _, err := loadRetailConfig(); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, value string }{{"RETAIL_TIMESCALE_SCHEMA", "kamino;test-secret"}, {"RETAIL_SOLANA_RPC_URL", "test-secret"}, {"RETAIL_DELEGATE_KEYPAIR", "test-secret"}, {"RETAIL_CROSS_MINT_ENABLED", "test-secret"}}
	for _, tc := range cases {
		t.Run(tc.name+tc.value, func(t *testing.T) {
			configureRetailForTest(t)
			setRetailInput(t, tc.name, tc.value)
			if _, err := loadRetailConfig(); err == nil || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("invalid configuration leaked or was accepted: %v", err)
			}
		})
	}
	setCredential(t, "RETAIL_DELEGATE_KEYPAIR", "")
	t.Setenv("POLICY_KEYPAIR", "test-secret")
	setCredential(t, "POLICY_KEYPAIR", "test-secret")
	t.Setenv("BACKYARD_POLICY_KEYPAIR", "test-secret")
	if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "RETAIL_DELEGATE_KEYPAIR") {
		t.Fatalf("unscoped credential substituted: %v", err)
	}
}

// The TS executor's defaults hold when the host sets nothing: no failed-sweep
// push. The push needs both credentials.
func TestRetailAutodepositSettingsDefaultToProduction(t *testing.T) {
	configureRetailForTest(t)
	cfg, err := loadRetailConfig()
	if err != nil || cfg.sweepNotifier != nil {
		t.Fatalf("defaults drifted: notifier=%v err=%v", cfg.sweepNotifier, err)
	}
	setCredential(t, "RETAIL_SWEEP_NOTIFY_ENDPOINT", "https://app.invalid/api/solana-week/sweep-notify")
	setCredential(t, "RETAIL_SWEEP_NOTIFY_SECRET", "test-secret")
	if cfg, err = loadRetailConfig(); err != nil || cfg.sweepNotifier == nil {
		t.Fatalf("settings ignored: notifier=%v err=%v", cfg.sweepNotifier, err)
	}
	for _, tc := range []struct{ name, value string }{{"RETAIL_SWEEP_NOTIFY_ENDPOINT", "http://app.invalid/test-secret"}, {"RETAIL_SWEEP_NOTIFY_SECRET", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			setCredential(t, "RETAIL_SWEEP_NOTIFY_ENDPOINT", "https://app.invalid/api/solana-week/sweep-notify")
			setCredential(t, "RETAIL_SWEEP_NOTIFY_SECRET", "test-secret")
			setCredential(t, tc.name, tc.value)
			if _, err := loadRetailConfig(); err == nil || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("invalid autodeposit setting accepted or leaked: %v", err)
			}
		})
	}
}

func TestRetailRejectsTwoKeysWhileAutodepositAndFleetHaveOneSigner(t *testing.T) {
	configureRetailForTest(t)
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 99
	key := retailKeyMaterialForTest(seed)
	setCredential(t, "RETAIL_FEE_PAYER_KEYPAIR", key)
	if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "same key") {
		t.Fatalf("unsupported signer graph accepted: %v", err)
	}
}

func TestRetailDiagnosticsRetainCancellationWithoutRenderingSecrets(t *testing.T) {
	source := fmt.Errorf("provider https://rpc.invalid/?api-key=test-secret: %w", context.Canceled)
	err := retailError("startup", source)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "test-secret") || strings.Contains(err.Error(), "rpc.invalid") {
		t.Fatalf("unsafe startup diagnostic: %v", err)
	}
	configureRetailForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runRetail(ctx, "invalid-owner", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled startup proceeded: %v", err)
	}
}

func TestRetailFamiliesNameEachWriterOnce(t *testing.T) {
	families, err := retailFamilies("fleet, lookup")
	if err != nil || len(families) != 2 || families[0] != engine.FamilyFleet || families[1] != engine.FamilyLookup {
		t.Fatalf("families %v %v", families, err)
	}
	for _, bad := range []string{"", "fleet,fleet", "observer", "backyard"} {
		if _, err := retailFamilies(bad); err == nil {
			t.Fatalf("RETAIL_FAMILIES=%q accepted", bad)
		}
	}
}

func TestRetailLaneHealthSuppressesOnlyGracefulShutdownCancel(t *testing.T) {
	live := context.Background()
	shutdown, cancelShutdown := context.WithCancel(context.Background())
	cancelShutdown()
	lockLost, cancelLockLost := context.WithCancelCause(context.Background())
	cancelLockLost(errFamilyLockLost)

	wrappedCancel := fmt.Errorf("getMultipleAccounts: %w", context.Canceled)
	wrappedDeadline := fmt.Errorf("getMultipleAccounts: %w", context.DeadlineExceeded)

	cases := []struct {
		name      string
		ctx       context.Context
		err       error
		wantError bool
	}{
		{"graceful_shutdown_wrapped_cancel", shutdown, wrappedCancel, false},
		{"graceful_shutdown_deadline", shutdown, wrappedDeadline, true},
		{"live_ctx_cancel", live, wrappedCancel, true},
		{"lock_lost_cancel", lockLost, wrappedCancel, true},
	}

	orig := slog.Default()
	t.Cleanup(func() { slog.SetDefault(orig) })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			facts := engine.NewFacts(prometheus.NewRegistry())
			laneHealth(tc.ctx, facts, engine.FamilyLookup, "lookup_planner")(tc.err)
			gotError := strings.Contains(buf.String(), `"level":"ERROR"`)
			if gotError != tc.wantError {
				t.Fatalf("logged ERROR = %v, want %v (log=%q)", gotError, tc.wantError, buf.String())
			}
		})
	}
}

func TestRetailRejectsCompromisedSolanaKeys(t *testing.T) {
	for _, compromised := range backyard.CompromisedSolanaKeys {
		if !isCompromisedRetailKey(compromised) {
			t.Fatalf("default denylist missed compromised key %s", compromised)
		}
	}

	makeKey := func(b byte) (ed25519.PrivateKey, string, string) {
		seed := make([]byte, ed25519.SeedSize)
		seed[0] = b
		key := ed25519.NewKeyFromSeed(seed)
		return key, retailKeyMaterialForTest(seed), base58.Encode(key[32:])
	}

	_, delegateMat, delegatePub := makeKey(41)
	_, feePayerMat, feePayerPub := makeKey(42)
	_, feeOnlyMat, feeOnlyPub := makeKey(43)
	feeOnlyJSON, err := json.Marshal([]string{feeOnlyMat})
	if err != nil {
		t.Fatal(err)
	}

	withDeniedPub := func(t *testing.T, denied string) {
		t.Helper()
		orig := isCompromisedRetailKey
		isCompromisedRetailKey = func(address string) bool {
			return address == denied || orig(address)
		}
		t.Cleanup(func() { isCompromisedRetailKey = orig })
	}

	t.Run("RETAIL_DELEGATE_KEYPAIR", func(t *testing.T) {
		configureRetailForTest(t)
		setCredential(t, "RETAIL_DELEGATE_KEYPAIR", delegateMat)
		setCredential(t, "RETAIL_FEE_PAYER_KEYPAIR", delegateMat)
		withDeniedPub(t, delegatePub)
		if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "RETAIL_DELEGATE_KEYPAIR") || !strings.Contains(err.Error(), "compromised") {
			t.Fatalf("compromised RETAIL_DELEGATE_KEYPAIR accepted or unclear error: %v", err)
		}
	})

	t.Run("RETAIL_FEE_PAYER_KEYPAIR", func(t *testing.T) {
		configureRetailForTest(t)
		setCredential(t, "RETAIL_DELEGATE_KEYPAIR", delegateMat)
		setCredential(t, "RETAIL_FEE_PAYER_KEYPAIR", feePayerMat)
		withDeniedPub(t, feePayerPub)
		if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "RETAIL_FEE_PAYER_KEYPAIR") || !strings.Contains(err.Error(), "compromised") {
			t.Fatalf("compromised RETAIL_FEE_PAYER_KEYPAIR accepted or unclear error: %v", err)
		}
	})

	t.Run("YIELD_ROUTE_FEE_PAYER_KEYPAIRS", func(t *testing.T) {
		configureRetailForTest(t)
		setCredential(t, "RETAIL_DELEGATE_KEYPAIR", delegateMat)
		setCredential(t, "RETAIL_FEE_PAYER_KEYPAIR", delegateMat)
		setCredential(t, "YIELD_ROUTE_FEE_PAYER_KEYPAIRS", string(feeOnlyJSON))
		withDeniedPub(t, feeOnlyPub)
		if _, err := loadRetailConfig(); err == nil || !strings.Contains(err.Error(), "YIELD_ROUTE_FEE_PAYER_KEYPAIRS") || !strings.Contains(err.Error(), "compromised") {
			t.Fatalf("compromised YIELD_ROUTE_FEE_PAYER_KEYPAIRS accepted or unclear error: %v", err)
		}
	})
}
