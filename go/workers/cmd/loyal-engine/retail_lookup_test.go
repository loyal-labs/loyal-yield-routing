package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/backyard"
	"github.com/mr-tron/base58"
)

func freshTestLookupKeypair() (ed25519.PrivateKey, string) {
	seed := sha256.Sum256([]byte("loyal-test-retail-lookup-authority-v1"))
	key := ed25519.NewKeyFromSeed(seed[:])
	return key, base58.Encode(key[ed25519.SeedSize:])
}

func TestRetailLookupDefaultHasNoKeyCapability(t *testing.T) {
	for _, mode := range []string{"", "reconcile-only"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("RETAIL_LOOKUP_MODE", mode)
			t.Setenv(retailLookupAuthorityEnv, "")
			t.Setenv("CREDENTIALS_DIRECTORY", "")
			setCredential(t, "RETAIL_LOOKUP_MANAGER_KEYPAIR", "test-secret")
			t.Setenv("POLICY_KEYPAIR", "test-secret")
			cfg, err := loadRetailLookupConfig()
			if err != nil || cfg.active || cfg.managerKey() != nil || len(cfg.manager) != 0 {
				t.Fatalf("recovery loaded signing authority: %v", err)
			}
		})
	}
}

func TestRetailLookupActiveRequiresConfiguredAuthorityAndExplicitBudget(t *testing.T) {
	freshKey, freshPub := freshTestLookupKeypair()
	otherSeed := sha256.Sum256([]byte("loyal-test-retail-lookup-mismatch"))
	otherMaterial := retailKeyMaterialForTest(otherSeed[:])
	freshMaterial := retailKeyMaterialForTest(freshKey.Seed())

	for _, test := range []struct {
		name, mode, authority, maximum, window, material string
	}{
		{"invalid mode", "publish", freshPub, "1", "24h", freshMaterial},
		{"missing authority", "active", "", "1", "24h", freshMaterial},
		{"compromised 62JLk authority", "active", backyard.CompromisedLegacyDelegate, "1", "24h", freshMaterial},
		{"compromised BAqg authority", "active", backyard.CompromisedLegacyAuthority, "1", "24h", freshMaterial},
		{"missing max lamports", "active", freshPub, "", "24h", freshMaterial},
		{"zero max lamports", "active", freshPub, "0", "24h", freshMaterial},
		{"overflow max lamports", "active", freshPub, "9223372036854775808", "24h", freshMaterial},
		{"short window", "active", freshPub, "1", "59s", freshMaterial},
		{"long window", "active", freshPub, "1", "366d", freshMaterial},
		{"fractional window", "active", freshPub, "1", "60.1s", freshMaterial},
		{"missing keypair", "active", freshPub, "1", "24h", ""},
		{"garbage keypair", "active", freshPub, "1", "24h", "test-secret"},
		{"mismatched keypair", "active", freshPub, "1", "24h", otherMaterial},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("RETAIL_LOOKUP_MODE", test.mode)
			t.Setenv(retailLookupAuthorityEnv, test.authority)
			t.Setenv("RETAIL_LOOKUP_MAX_LAMPORTS", test.maximum)
			t.Setenv("RETAIL_LOOKUP_BUDGET_WINDOW", test.window)
			t.Setenv("CREDENTIALS_DIRECTORY", "")
			setCredential(t, "RETAIL_LOOKUP_MANAGER_KEYPAIR", test.material)
			t.Setenv("POLICY_KEYPAIR", "test-secret")
			if _, err := loadRetailLookupConfig(); err == nil || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("invalid authority accepted or material leaked: %v", err)
			}
		})
	}

	// Valid fresh authority + matching keypair succeeds.
	t.Run("fresh configured authority succeeds", func(t *testing.T) {
		t.Setenv("RETAIL_LOOKUP_MODE", "active")
		t.Setenv(retailLookupAuthorityEnv, freshPub)
		t.Setenv("RETAIL_LOOKUP_MAX_LAMPORTS", "5000000")
		t.Setenv("RETAIL_LOOKUP_BUDGET_WINDOW", "24h")
		t.Setenv("CREDENTIALS_DIRECTORY", "")
		setCredential(t, "RETAIL_LOOKUP_MANAGER_KEYPAIR", freshMaterial)
		cfg, err := loadRetailLookupConfig()
		if err != nil || !cfg.active || cfg.authority != freshPub {
			t.Fatalf("valid fresh authority rejected: cfg=%+v err=%v", cfg, err)
		}
		got, err := cfg.managerKey()(context.Background(), freshPub)
		if err != nil || !got.Equal(freshKey) {
			t.Fatalf("managerKey failed for configured authority: err=%v", err)
		}
	})
}

func TestRetailLookupCallbackRefusesWrongOrCompromisedAuthorityAndCancellation(t *testing.T) {
	freshKey, freshPub := freshTestLookupKeypair()
	otherKey := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	cfg := retailLookupConfig{active: true, authority: freshPub, manager: otherKey}
	callback := cfg.managerKey()
	if _, err := callback(context.Background(), freshPub); err == nil {
		t.Fatal("mismatched manager obtained a signing grant")
	}
	if _, err := callback(context.Background(), "foreign-authority"); err == nil {
		t.Fatal("foreign operation obtained a signing grant")
	}
	for _, compromised := range backyard.CompromisedSolanaKeys {
		compromisedCfg := retailLookupConfig{active: true, authority: compromised, manager: freshKey}
		if _, err := compromisedCfg.managerKey()(context.Background(), compromised); err == nil {
			t.Fatalf("compromised authority %s obtained a signing grant", compromised)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := callback(ctx, freshPub); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled callback obtained signing authority")
	}
}
