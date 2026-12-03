package earn

import (
	"context"
	"fmt"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
)

const (
	policyFinalizerInterval    = 15 * time.Second
	policyFinalizerPassTimeout = 30 * time.Second
	policyFinalizerBatchSize   = 100
	policyFinalizerMaxPages    = 10
)

type UnfinalizedRoutePolicy struct {
	ID                int64
	Settings          string
	PolicySeed        int64
	PolicyAccount     string
	VaultIndex        int16
	DelegatedSigners  []string
	Threshold         int32
	LastSeenSlot      int64
	LastSeenSignature string
}

type PolicyFinalizerOutcome struct {
	Checked    int
	Promoted   int
	Pending    int
	Unverified int
}

type unverifiedPolicyFinding struct {
	row    UnfinalizedRoutePolicy
	reason string
}

type policyFinalizerRPC interface {
	Accounts(ctx context.Context, keys []solana.PublicKey, commitment rpc.CommitmentType, minContextSlot uint64) (uint64, []*chain.Account, error)
}

type policyFinalizerStore interface {
	ListUnfinalizedRoutePolicies(ctx context.Context, cluster string, afterSlot, afterID int64, limit int) ([]UnfinalizedRoutePolicy, error)
	PromoteRoutePolicyFinalized(ctx context.Context, id, lastSeenSlot int64, lastSeenSignature, cluster string) (bool, error)
}

func (s *Store) ListUnfinalizedRoutePolicies(ctx context.Context, cluster string, afterSlot, afterID int64, limit int) ([]UnfinalizedRoutePolicy, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, settings, policy_seed, policy_account, vault_index,
		       delegated_signers, threshold, last_seen_slot, last_seen_signature
		FROM loyal_yield.route_policies
		WHERE active
		  AND cluster IN ($1, 'unknown')
		  AND (NOT finalized_eligible OR source_commitment <> 'finalized')
		  AND (last_seen_slot > $2 OR (last_seen_slot = $2 AND id > $3))
		ORDER BY last_seen_slot ASC, id ASC
		LIMIT $4`, cluster, afterSlot, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list unfinalized route policies: %w", err)
	}
	defer rows.Close()
	var out []UnfinalizedRoutePolicy
	for rows.Next() {
		var row UnfinalizedRoutePolicy
		if err := rows.Scan(
			&row.ID, &row.Settings, &row.PolicySeed, &row.PolicyAccount, &row.VaultIndex,
			&row.DelegatedSigners, &row.Threshold, &row.LastSeenSlot, &row.LastSeenSignature,
		); err != nil {
			return nil, fmt.Errorf("scan unfinalized route policy: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unfinalized route policies: %w", err)
	}
	return out, nil
}

func (s *Store) PromoteRoutePolicyFinalized(ctx context.Context, id, lastSeenSlot int64, lastSeenSignature, cluster string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE loyal_yield.route_policies
		SET source_commitment = 'finalized',
		    finalized_eligible = TRUE,
		    cluster = CASE WHEN cluster = 'unknown' THEN $4 ELSE cluster END,
		    last_seen_at = now()
		WHERE id = $1
		  AND active
		  AND cluster IN ($4, 'unknown')
		  AND last_seen_slot = $2
		  AND last_seen_signature = $3
		  AND (NOT finalized_eligible OR source_commitment <> 'finalized')`,
		id, lastSeenSlot, lastSeenSignature, cluster)
	if err != nil {
		return false, fmt.Errorf("promote finalized route policy %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (a *Application) PromoteFinalizedPolicies(ctx context.Context) (PolicyFinalizerOutcome, error) {
	if a == nil || a.store == nil || a.rpc == nil || a.cluster == "" {
		return PolicyFinalizerOutcome{}, nil
	}
	outcome, findings, err := promoteFinalizedPolicies(ctx, a.store, a.rpc, a.cluster, policyFinalizerBatchSize, policyFinalizerMaxPages)
	if err != nil {
		return outcome, err
	}
	if a.logger != nil {
		for _, finding := range findings {
			a.logger.Warn("route policy failed finalized verification",
				"event", "route_policy_finalizer_unverified",
				"policy_id", finding.row.ID,
				"policy_account", finding.row.PolicyAccount,
				"settings", finding.row.Settings,
				"last_seen_slot", finding.row.LastSeenSlot,
				"reason", finding.reason,
			)
		}
	}
	return outcome, nil
}

func (a *Application) RunPolicyFinalizer(ctx context.Context) {
	if a == nil || a.store == nil || a.rpc == nil || a.cluster == "" {
		return
	}
	reported := map[int64]string{}
	runPass := func() {
		passCtx, cancel := context.WithTimeout(ctx, policyFinalizerPassTimeout)
		defer cancel()
		outcome, findings, err := promoteFinalizedPolicies(passCtx, a.store, a.rpc, a.cluster, policyFinalizerBatchSize, policyFinalizerMaxPages)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if a.facts != nil {
				a.facts.Failed(engine.FamilyObserver, "route_policy_finalizer")
			}
			if a.logger != nil {
				a.logger.Warn("route policy finalizer pass failed", "event", "route_policy_finalizer_failed", "error", err)
			}
			return
		}
		current := make(map[int64]string, len(findings))
		for _, finding := range findings {
			marker := finding.row.LastSeenSignature + ":" + finding.reason
			current[finding.row.ID] = marker
			if reported[finding.row.ID] != marker && a.logger != nil {
				a.logger.Warn("route policy failed finalized verification",
					"event", "route_policy_finalizer_unverified",
					"policy_id", finding.row.ID,
					"policy_account", finding.row.PolicyAccount,
					"settings", finding.row.Settings,
					"last_seen_slot", finding.row.LastSeenSlot,
					"reason", finding.reason,
				)
			}
		}
		reported = current
		if outcome.Promoted > 0 && a.logger != nil {
			a.logger.Info("promoted finalized route policies",
				"event", "route_policies_finalized",
				"promoted", outcome.Promoted,
				"checked", outcome.Checked,
				"pending", outcome.Pending,
				"unverified", outcome.Unverified,
			)
		}
	}
	runPass()
	ticker := time.NewTicker(policyFinalizerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runPass()
		}
	}
}

func promoteFinalizedPolicies(
	ctx context.Context,
	store policyFinalizerStore,
	client policyFinalizerRPC,
	cluster string,
	batchSize int,
	maxPages int,
) (PolicyFinalizerOutcome, []unverifiedPolicyFinding, error) {
	var outcome PolicyFinalizerOutcome
	var findings []unverifiedPolicyFinding
	afterSlot := int64(-1)
	afterID := int64(0)
	for range maxPages {
		rows, err := store.ListUnfinalizedRoutePolicies(ctx, cluster, afterSlot, afterID, batchSize)
		if err != nil {
			return outcome, findings, err
		}
		if len(rows) == 0 {
			break
		}
		last := rows[len(rows)-1]
		afterSlot, afterID = last.LastSeenSlot, last.ID

		keys := make([]solana.PublicKey, 0, len(rows))
		keyRowIndexes := make([]int, 0, len(rows))
		for i, row := range rows {
			outcome.Checked++
			key, err := solana.PublicKeyFromBase58(row.PolicyAccount)
			if err != nil {
				outcome.Unverified++
				findings = append(findings, unverifiedPolicyFinding{row: row, reason: "invalid_policy_account"})
				continue
			}
			keys = append(keys, key)
			keyRowIndexes = append(keyRowIndexes, i)
		}
		if len(keys) > 0 {
			finalizedSlot, accounts, err := client.Accounts(ctx, keys, rpc.CommitmentFinalized, 0)
			if err != nil {
				return outcome, findings, fmt.Errorf("read finalized route policies: %w", err)
			}
			if len(accounts) != len(keys) {
				return outcome, findings, fmt.Errorf("read finalized route policies: got %d accounts for %d keys", len(accounts), len(keys))
			}
			for batchIndex, rowIndex := range keyRowIndexes {
				row := rows[rowIndex]
				verified, pending, reason := verifyFinalizedPolicyAccount(row, accounts[batchIndex], finalizedSlot)
				switch {
				case pending:
					outcome.Pending++
				case !verified:
					outcome.Unverified++
					findings = append(findings, unverifiedPolicyFinding{row: row, reason: reason})
				default:
					promoted, err := store.PromoteRoutePolicyFinalized(ctx, row.ID, row.LastSeenSlot, row.LastSeenSignature, cluster)
					if err != nil {
						return outcome, findings, err
					}
					if promoted {
						outcome.Promoted++
					}
				}
			}
		}
		if len(rows) < batchSize {
			break
		}
	}
	return outcome, findings, nil
}

func verifyFinalizedPolicyAccount(row UnfinalizedRoutePolicy, account *chain.Account, finalizedSlot uint64) (verified bool, pending bool, reason string) {
	if row.LastSeenSlot <= 0 {
		return false, false, "non_positive_last_seen_slot"
	}
	if finalizedSlot < uint64(row.LastSeenSlot) {
		return false, true, "slot_not_finalized"
	}
	if account == nil {
		return false, false, "account_missing_at_finalized"
	}
	decoded, err := squads.DecodePolicyAccount(account)
	if err != nil {
		return false, false, "decode_failed"
	}
	if decoded.Kind != squads.PolicyProgramInteraction {
		return false, false, "unexpected_policy_kind"
	}
	if decoded.Settings.String() != row.Settings {
		return false, false, "settings_mismatch"
	}
	if row.PolicySeed < 0 || decoded.Seed != uint64(row.PolicySeed) {
		return false, false, "seed_mismatch"
	}
	expectedPDA, _, err := squads.PolicyAddress(decoded.Settings, decoded.Seed)
	if err != nil || expectedPDA != account.Key || account.Key.String() != row.PolicyAccount {
		return false, false, "pda_mismatch"
	}
	if decoded.AccountIndex == nil || int16(*decoded.AccountIndex) != row.VaultIndex {
		return false, false, "vault_index_mismatch"
	}
	if int32(decoded.Threshold) != row.Threshold {
		return false, false, "threshold_mismatch"
	}
	decodedSigners := make([]solana.PublicKey, 0, len(decoded.Signers))
	for _, signer := range decoded.Signers {
		decodedSigners = append(decodedSigners, signer.Key)
	}
	decodedSigners = uniqueKeys(decodedSigners)
	rowSigners := make([]solana.PublicKey, 0, len(row.DelegatedSigners))
	for _, raw := range row.DelegatedSigners {
		key, err := solana.PublicKeyFromBase58(raw)
		if err != nil {
			return false, false, "invalid_row_signer"
		}
		rowSigners = append(rowSigners, key)
	}
	rowSigners = uniqueKeys(rowSigners)
	if len(decodedSigners) == 0 || !sameKeySet(decodedSigners, rowSigners) {
		return false, false, "signers_mismatch"
	}
	return true, false, ""
}
