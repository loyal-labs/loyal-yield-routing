package fleetexec

import (
	"errors"
	"slices"
	"strings"
)

const (
	retiredLookupAuthority62JLk = "62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5"
	retiredLookupAuthorityBAqg  = "BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ"
)

// retiredLookupAuthorities lists permanently retired compromised Solana keys
// shared by Go guards and bound as SQL text[] parameters.
var retiredLookupAuthorities = []string{
	retiredLookupAuthority62JLk,
	retiredLookupAuthorityBAqg,
}

var errRetiredLookupAuthority = errors.New("lookup table authority or payer is a retired compromised key")

func isRetiredLookupAuthority(address string) bool {
	return slices.Contains(retiredLookupAuthorities, strings.TrimSpace(address))
}

func expectedLookupShardAuthority(t lookupCatalogPhysical, familyAuthority string) string {
	if t.frozen && t.authority != "" {
		return t.authority
	}
	return familyAuthority
}
