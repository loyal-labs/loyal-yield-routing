package backyard

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/solana-foundation/solana-go/v2"
)

var (
	testBackyardDelegateSeed = sha256.Sum256([]byte("loyal-test-backyard-delegate-v1"))
	testBackyardDelegatePriv = ed25519.NewKeyFromSeed(testBackyardDelegateSeed[:])
	testBackyardDelegatePub  = publicKeyFromBytes(testBackyardDelegatePriv.Public().(ed25519.PublicKey))
	testBackyardDelegate     = encodeBase58(testBackyardDelegatePub[:])
)

func testManifest(v *Vault) RouteManifest {
	m, err := v.manifest.withDelegate(testBackyardDelegatePub)
	if err != nil {
		panic(err)
	}
	return m
}

func testCredentials() Credentials {
	return Credentials{key: append(ed25519.PrivateKey(nil), testBackyardDelegatePriv...), delegate: testBackyardDelegatePub}
}

func testKeypairJSON(t *testing.T, key ed25519.PrivateKey) string {
	t.Helper()
	nums := make([]int, len(key))
	for i, b := range key {
		nums[i] = int(b)
	}
	raw, err := json.Marshal(nums)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBackyardRefusesCompromisedKeysAndWorksWithFreshDelegate(t *testing.T) {
	// Cold authority rotated to J4dw and loopingTreasuryUSDC matches its canonical USDC ATA.
	if backyardSettingsSigner != "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV" {
		t.Fatalf("backyardSettingsSigner = %s, want J4dw...", backyardSettingsSigner)
	}
	wantATA, err := spl.AssociatedTokenAddress(solanaKey(backyardSettingsSigner), solanaKey(fleet.USDCMint), solana.TokenProgramID)
	if err != nil || loopingTreasuryUSDC != wantATA.String() {
		t.Fatalf("loopingTreasuryUSDC = %s, want %s (err=%v)", loopingTreasuryUSDC, wantATA, err)
	}

	// Compromised keys 62JLk and BAqg are rejected everywhere.
	for _, compromised := range CompromisedSolanaKeys {
		if !IsCompromisedSolanaKey(compromised) {
			t.Fatalf("IsCompromisedSolanaKey(%s) = false", compromised)
		}
		if _, err := ParseDelegatePublicKey(compromised); err == nil {
			t.Fatalf("ParseDelegatePublicKey accepted compromised key %s", compromised)
		}
		if _, err := ParseCredentialsForDelegate(testKeypairJSON(t, testBackyardDelegatePriv), compromised); err == nil {
			t.Fatalf("ParseCredentialsForDelegate accepted compromised delegate %s", compromised)
		}
		if _, err := rwa.manifest.withDelegate(mustKey(compromised)); err == nil {
			t.Fatalf("withDelegate accepted compromised key %s", compromised)
		}
		if _, err := OpenViewForDelegate(context.Background(), nil, nil, rwa.Name, compromised); err == nil {
			t.Fatalf("OpenViewForDelegate accepted compromised key %s", compromised)
		}
		if err := ActivatePerformanceFeeForDelegate(context.Background(), nil, "", "", compromised, 1_000_000, false); err == nil {
			t.Fatalf("ActivatePerformanceFeeForDelegate accepted compromised key %s", compromised)
		}
	}

	// Missing BACKYARD_DELEGATE_PUBLIC_KEY fails closed.
	t.Setenv(BackyardDelegateEnv, "")
	if _, err := ConfiguredDelegatePublicKey(); err == nil {
		t.Fatal("ConfiguredDelegatePublicKey accepted empty env")
	}
	if _, err := ParseCredentials(testKeypairJSON(t, testBackyardDelegatePriv)); err == nil {
		t.Fatal("ParseCredentials accepted missing BACKYARD_DELEGATE_PUBLIC_KEY")
	}
	if _, _, _, err := compileRequest(rwa.manifest, BridgeBuildRequest{}); err == nil {
		t.Fatal("compileRequest accepted manifest without configured delegate")
	}

	// Works with ANY fresh non-compromised configured delegate keypair.
	for _, label := range []string{"fresh-delegate-alpha", "fresh-delegate-beta"} {
		seed := sha256.Sum256([]byte(label))
		priv := ed25519.NewKeyFromSeed(seed[:])
		pub := encodeBase58(priv.Public().(ed25519.PublicKey))
		material := testKeypairJSON(t, priv)

		t.Setenv(BackyardDelegateEnv, pub)
		gotPub, err := ConfiguredDelegatePublicKey()
		if err != nil || gotPub != pub {
			t.Fatalf("%s: ConfiguredDelegatePublicKey = %q, %v", label, gotPub, err)
		}
		creds, err := ParseCredentials(material)
		if err != nil || creds.DelegatePublicKey() != pub {
			t.Fatalf("%s: ParseCredentials failed: %v", label, err)
		}
		signer, err := creds.signer()
		if err != nil || !signer.Equal(priv) {
			t.Fatalf("%s: creds.signer failed: %v", label, err)
		}
		// Mismatched keypair vs BACKYARD_DELEGATE_PUBLIC_KEY must fail closed.
		if _, err := ParseCredentials(testKeypairJSON(t, testBackyardDelegatePriv)); err == nil || strings.Contains(err.Error(), material) {
			t.Fatalf("%s: mismatched keypair accepted or leaked secret: %v", label, err)
		}
		// Fresh delegate can bind a manifest and sign a message cleanly.
		m, err := rwa.manifest.withDelegate(creds.delegate)
		if err != nil {
			t.Fatalf("%s: withDelegate failed: %v", label, err)
		}
		req := bridgeTestRequest(VoltrAllocateToSquads, 100_000)
		msg, blockhash, height, err := compileRequest(m, req)
		if err != nil {
			t.Fatalf("%s: compileRequest failed: %v", label, err)
		}
		signed, err := signMessage(signer, creds.delegate, msg, blockhash, height)
		if err != nil || len(signed.signedWire) == 0 {
			t.Fatalf("%s: signMessage failed: %v", label, err)
		}
		decoded, err := decodeV1Message(msg)
		if err != nil || decoded.AccountKeys[0].String() != pub {
			t.Fatalf("%s: message fee payer = %v, want %s (err=%v)", label, decoded.AccountKeys[0], pub, err)
		}
	}
}
