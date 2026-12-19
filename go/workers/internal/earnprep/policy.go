package earnprep

import (
	"errors"
	"strings"

	"github.com/solana-foundation/solana-go/v2"
)

var (
	// RetiredCompromisedRouterSigner is the legacy hot router/delegate key
	// compromised in the 2026-12-18/19 incident and permanently retired.
	RetiredCompromisedRouterSigner = solana.MustPublicKeyFromBase58("62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5")
	// CompromisedLegacyAuthority is the legacy Squads cold authority key
	// compromised in the 2026-12-18/19 incident and permanently retired.
	CompromisedLegacyAuthority = solana.MustPublicKeyFromBase58("BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ")
)

// ErrCompromisedPolicySigner is returned by ParsePolicySigner when the
// configured Earn router public key is a permanently retired compromised key.
var ErrCompromisedPolicySigner = errors.New("EARN_YIELD_ROUTER_PUBLIC_KEY: compromised retired key is forbidden")

// IsCompromisedPolicySigner reports whether key is a permanently retired
// compromised key that must never be used as an active Earn policy signer.
func IsCompromisedPolicySigner(key solana.PublicKey) bool {
	return key == RetiredCompromisedRouterSigner || key == CompromisedLegacyAuthority
}

func ParsePolicySigner(raw string) (solana.PublicKey, error) {
	key, err := solana.PublicKeyFromBase58(strings.TrimSpace(raw))
	if err != nil {
		return solana.PublicKey{}, errors.New("EARN_YIELD_ROUTER_PUBLIC_KEY: want a base58 public key")
	}
	if IsCompromisedPolicySigner(key) {
		return solana.PublicKey{}, ErrCompromisedPolicySigner
	}
	return key, nil
}
