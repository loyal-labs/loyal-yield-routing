package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/backyard"
	"github.com/solana-foundation/solana-go/v2"
)

func TestPolicyApplyRejectsCompromisedKeysAndEnforcesJ4dwForBackyardSettings(t *testing.T) {
	settings := solana.MustPublicKeyFromBase58(backyardSettingsPDA)
	j4dw := solana.MustPublicKeyFromBase58(backyard.BackyardSettingsSigner)
	baqg := solana.MustPublicKeyFromBase58(backyard.CompromisedLegacyAuthority)
	seed := sha256.Sum256([]byte("loyal-test-fresh-policy-delegate"))
	freshDelegate := solana.PrivateKey(ed25519.NewKeyFromSeed(seed[:])).PublicKey()
	otherSeed := sha256.Sum256([]byte("loyal-test-other-signer"))
	otherSigner := solana.PrivateKey(ed25519.NewKeyFromSeed(otherSeed[:])).PublicKey()

	// Fresh delegate + J4dw signer succeeds on Backyard Settings.
	got, err := validatePolicyApplyTarget(settings, freshDelegate.String(), j4dw)
	if err != nil || got != freshDelegate {
		t.Fatalf("valid J4dw + fresh delegate rejected: got=%s err=%v", got, err)
	}

	// Compromised delegates (62JLk, BAqg) must be refused.
	for _, compromised := range backyard.CompromisedSolanaKeys {
		if _, err := validatePolicyApplyTarget(settings, compromised, j4dw); err == nil {
			t.Fatalf("compromised delegate %s accepted", compromised)
		}
	}

	// Legacy BAqg signer or non-J4dw signer must be refused for Backyard Settings.
	if _, err := validatePolicyApplyTarget(settings, freshDelegate.String(), baqg); err == nil {
		t.Fatal("compromised BAqg signer accepted")
	}
	if _, err := validatePolicyApplyTarget(settings, freshDelegate.String(), otherSigner); err == nil {
		t.Fatal("non-J4dw signer accepted for Backyard Settings")
	}
}
