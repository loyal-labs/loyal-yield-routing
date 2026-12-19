package backyard

import (
	"fmt"
	"os"
	"strings"

	"github.com/solana-foundation/solana-go/v2"
)

const (
	// BackyardSettingsSigner is the active Squads Settings cold authority
	// (rotated from BAqg after the 2026-12-18/19 compromise).
	BackyardSettingsSigner = "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV"
	// BackyardDelegateEnv names the environment variable that configures the
	// active hot delegated executor public key.
	BackyardDelegateEnv = "BACKYARD_DELEGATE_PUBLIC_KEY"

	// Explicit denylist of compromised and on-chain revoked Solana keys (2026-12-18/19).
	CompromisedLegacyAuthority = "BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ"
	CompromisedLegacyDelegate  = "62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5"
)

// CompromisedSolanaKeys lists Solana public keys that were compromised and
// revoked on-chain. Active authority, delegate, and signer configuration must
// fail closed if any key in this list is supplied.
var CompromisedSolanaKeys = []string{
	CompromisedLegacyDelegate,
	CompromisedLegacyAuthority,
}

// IsCompromisedSolanaKey reports whether address matches a revoked/compromised
// Solana public key.
func IsCompromisedSolanaKey(address string) bool {
	trimmed := strings.TrimSpace(address)
	for _, revoked := range CompromisedSolanaKeys {
		if trimmed == revoked {
			return true
		}
	}
	return false
}

// ParseDelegatePublicKey validates a configured Solana public key for active
// delegate/authority use, failing closed if blank, malformed, off-curve, or on
// the compromised-key denylist.
func ParseDelegatePublicKey(value string) (string, error) {
	key, err := parseDelegateKey(value)
	if err != nil {
		return "", err
	}
	return encodeBase58(key[:]), nil
}

// ConfiguredDelegatePublicKey reads and validates BACKYARD_DELEGATE_PUBLIC_KEY,
// failing closed if unset, malformed, or compromised.
func ConfiguredDelegatePublicKey() (string, error) {
	key, err := configuredDelegateKey()
	if err != nil {
		return "", err
	}
	return encodeBase58(key[:]), nil
}

func configuredDelegateKey() (publicKey, error) {
	raw := strings.TrimSpace(os.Getenv(BackyardDelegateEnv))
	if raw == "" {
		return publicKey{}, fmt.Errorf("%s is required", BackyardDelegateEnv)
	}
	return parseDelegateKey(raw)
}

func parseDelegateKey(value string) (publicKey, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return publicKey{}, fmt.Errorf("delegated executor public key is required")
	}
	if IsCompromisedSolanaKey(trimmed) {
		return publicKey{}, fmt.Errorf("compromised Solana key %s is forbidden", trimmed)
	}
	key, err := decodeKey(trimmed)
	if err != nil {
		return publicKey{}, fmt.Errorf("invalid delegated executor public key: %w", err)
	}
	if err := validateDelegateKey(key); err != nil {
		return publicKey{}, err
	}
	return key, nil
}

func validateDelegateKey(key publicKey) error {
	if key == (publicKey{}) {
		return fmt.Errorf("Backyard delegated executor is not configured")
	}
	if !solana.IsOnCurve(key[:]) {
		return fmt.Errorf("Backyard delegated executor must be an on-curve public key")
	}
	encoded := encodeBase58(key[:])
	if IsCompromisedSolanaKey(encoded) {
		return fmt.Errorf("compromised Solana key %s is forbidden as Backyard delegate", encoded)
	}
	return nil
}
