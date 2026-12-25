package earn

import (
	"context"
	"fmt"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

type policyAccounts interface {
	Accounts(ctx context.Context, keys []solana.PublicKey, commitment rpc.CommitmentType, minContextSlot uint64) (uint64, []*chain.Account, error)
}

// RemovedPolicy is a policy we still record as open that no longer exists.
type RemovedPolicy struct {
	PolicyRemovalInput
	// RunsVault marks the route an active vault runs on. Closing its record
	// switches the vault off, so a person must look at it first.
	RunsVault bool
	lastSeen  uint64
}

// RemovedPolicies lists the open policy records whose policy account is gone
// at finalized commitment, and how many records were checked. Records younger
// than an hour are left out: a client may record a policy before it lands.
func (s *Store) RemovedPolicies(ctx context.Context, accounts policyAccounts) (removed []RemovedPolicy, checked int, err error) {
	rows, err := s.pool.Query(ctx, `
        SELECT open.policy_account, open.settings, open.authority, max(open.last_seen_slot), bool_or(open.runs_vault)
        FROM (
            SELECT policy_account, settings, authority, last_seen_slot, first_seen_at,
                EXISTS (SELECT 1 FROM loyal_yield.managed_vaults AS vault WHERE vault.active_policy_id = route.id AND vault.active) AS runs_vault
            FROM loyal_yield.route_policies AS route WHERE active AND cluster <> 'devnet'
            UNION ALL
            SELECT policy_account, settings, authority, last_seen_slot, first_seen_at, FALSE
            FROM loyal_yield.balance_sweep_policies WHERE active
            UNION ALL
            SELECT policy_account, settings, authority, last_seen_slot, first_seen_at, FALSE
            FROM loyal_yield.balance_sweep_targets WHERE chain_status <> 'closed'
        ) AS open
        GROUP BY open.policy_account, open.settings, open.authority
        HAVING max(open.first_seen_at) < now() - interval '1 hour'
        ORDER BY open.policy_account`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var open []RemovedPolicy
	var keys []solana.PublicKey
	var newest uint64
	for rows.Next() {
		policy := RemovedPolicy{PolicyRemovalInput: PolicyRemovalInput{Cluster: "mainnet-beta", SourceCommitment: "finalized"}}
		if err := rows.Scan(&policy.PolicyAccount, &policy.Settings, &policy.Authority, &policy.lastSeen, &policy.RunsVault); err != nil {
			return nil, 0, err
		}
		key, err := solana.PublicKeyFromBase58(policy.PolicyAccount)
		if err != nil {
			return nil, 0, fmt.Errorf("recorded policy account %q: %w", policy.PolicyAccount, err)
		}
		policy.Signature = "reconciled_missing_policy:" + policy.PolicyAccount
		open, keys, newest = append(open, policy), append(keys, key), max(newest, policy.lastSeen)
	}
	if err := rows.Err(); err != nil || len(open) == 0 {
		return nil, 0, err
	}
	slot, found, err := accounts.Accounts(ctx, keys, rpc.CommitmentFinalized, newest)
	if err != nil {
		return nil, 0, err
	}
	for i, policy := range open {
		if account := found[i]; account == nil || account.Owner != squads.ProgramID {
			policy.Slot = slot
			removed = append(removed, policy)
		}
	}
	// Every open policy gone at once means a wrong or broken node, not users.
	if len(removed) == len(open) && len(open) > 1 {
		return nil, len(open), fmt.Errorf("the node knows none of the %d recorded policies", len(open))
	}
	return removed, len(open), nil
}
