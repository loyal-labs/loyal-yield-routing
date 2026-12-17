package webapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type relationKind int

const (
	tableRelation relationKind = iota
	sequenceRelation
	rowLockRelation
)

var ErrRelationUnresolved = errors.New("relation does not resolve")

var privilegeChecks = [...]string{
	tableRelation:    "SELECT to_regclass($1) IS NOT NULL, has_table_privilege(current_user, to_regclass($1), $2)",
	sequenceRelation: "SELECT to_regclass($1) IS NOT NULL, has_sequence_privilege(current_user, to_regclass($1), $2)",
	rowLockRelation:  "SELECT to_regclass($1) IS NOT NULL, has_any_column_privilege(current_user, to_regclass($1), $2)",
}

func publicUnlessQualified(relation string) string {
	if strings.Contains(relation, ".") {
		return relation
	}
	return "public." + relation
}

type Grant struct {
	kind                relationKind
	relation, privilege string
}

func TableGrant(table, privilege string) Grant {
	return Grant{kind: tableRelation, relation: publicUnlessQualified(table), privilege: privilege}
}

func SequenceGrant(sequence, privilege string) Grant {
	return Grant{kind: sequenceRelation, relation: publicUnlessQualified(sequence), privilege: privilege}
}

// RowLockGrant is what SELECT ... FOR SHARE needs: UPDATE on any one column.
func RowLockGrant(table string) Grant {
	return Grant{kind: rowLockRelation, relation: publicUnlessQualified(table), privilege: "UPDATE"}
}

func (g Grant) String() string {
	if g.kind == rowLockRelation {
		return "UPDATE (any column, for FOR SHARE) on " + g.relation
	}
	return g.privilege + " on " + g.relation
}

var ContentGrants = []Grant{
	TableGrant("summaries", "SELECT"),
	TableGrant("communities", "SELECT"),
	TableGrant("trusted_dapps", "SELECT"),
	TableGrant("library_sections", "SELECT"),
	TableGrant("library_articles", "SELECT"),
}

var StatsGrants = []Grant{
	TableGrant("public.loyal_stats_snapshots", "SELECT"),
}

var EarnMaxGrants = []Grant{
	TableGrant("earn_max_invite_redemptions", "SELECT"),
	TableGrant("earn_max_invite_redemptions", "INSERT"),
}

var AgentBetaGrants = []Grant{
	TableGrant("agent_beta_invites", "SELECT"),
	TableGrant("agent_beta_invites", "UPDATE"),
	TableGrant("agent_beta_access", "SELECT"),
	TableGrant("agent_beta_access", "INSERT"),
	TableGrant("agent_beta_access", "UPDATE"),
	TableGrant("agent_beta_waitlist", "SELECT"),
	TableGrant("agent_beta_waitlist", "INSERT"),
	TableGrant("agent_beta_waitlist", "UPDATE"),
}

var AgentAuthGrants = []Grant{
	TableGrant("agent_oauth_clients", "SELECT"),
	TableGrant("agent_oauth_clients", "INSERT"),
	TableGrant("agent_oauth_clients", "UPDATE"),
	TableGrant("agent_grants", "SELECT"),
	TableGrant("agent_grants", "INSERT"),
	TableGrant("agent_grants", "UPDATE"),
	TableGrant("agent_oauth_codes", "SELECT"),
	TableGrant("agent_oauth_codes", "INSERT"),
	TableGrant("agent_oauth_codes", "UPDATE"),
	TableGrant("agent_refresh_tokens", "SELECT"),
	TableGrant("agent_refresh_tokens", "INSERT"),
	TableGrant("agent_refresh_tokens", "UPDATE"),
	TableGrant("agent_api_keys", "SELECT"),
	TableGrant("agent_api_keys", "INSERT"),
	TableGrant("agent_api_keys", "UPDATE"),
	TableGrant("agent_pairing_sessions", "SELECT"),
	TableGrant("agent_pairing_sessions", "INSERT"),
	TableGrant("agent_pairing_sessions", "UPDATE"),
	TableGrant("agent_audit_events", "SELECT"),
	TableGrant("agent_audit_events", "INSERT"),
}

var AgentIntentGrants = []Grant{
	TableGrant("agent_quotes", "SELECT"),
	TableGrant("agent_quotes", "INSERT"),
	TableGrant("agent_quotes", "UPDATE"),
	TableGrant("agent_approval_intents", "SELECT"),
	TableGrant("agent_approval_intents", "INSERT"),
	TableGrant("agent_approval_intents", "UPDATE"),
}

var AgentPolicyGrants = []Grant{
	TableGrant("agent_squads_policies", "SELECT"),
	TableGrant("agent_squads_policies", "INSERT"),
	TableGrant("agent_squads_policies", "UPDATE"),
	TableGrant("agent_internal_moves", "SELECT"),
	TableGrant("agent_internal_moves", "INSERT"),
	TableGrant("agent_internal_moves", "UPDATE"),
	TableGrant("agent_vault_exit_reservations", "SELECT"),
	TableGrant("agent_vault_exit_reservations", "INSERT"),
	TableGrant("agent_vault_exit_reservations", "UPDATE"),
}

var AgentSpendingGrants = []Grant{
	TableGrant("agent_trusted_destinations", "SELECT"),
	TableGrant("agent_trusted_destinations", "INSERT"),
	TableGrant("agent_trusted_destinations", "UPDATE"),
	TableGrant("agent_spending_reservations", "SELECT"),
	TableGrant("agent_spending_reservations", "INSERT"),
	TableGrant("agent_spending_reservations", "UPDATE"),
}

var PushGrants = []Grant{
	TableGrant("push_tokens", "SELECT"),
	TableGrant("push_tokens", "INSERT"),
	TableGrant("push_tokens", "UPDATE"),
	TableGrant("push_tokens", "DELETE"),
}

var YieldGrants = []Grant{
	TableGrant("loyal_yield.multiply_operations", "SELECT"),
	TableGrant("loyal_yield.multiply_route_states", "SELECT"),
	TableGrant("loyal_yield.multiply_route_current_apy_days", "SELECT"),
}

var WithdrawalConsentGrants = []Grant{
	TableGrant("loyal_yield.earn_max_withdrawal_consents", "SELECT"),
	TableGrant("loyal_yield.earn_max_withdrawal_consents", "INSERT"),
}

var WithdrawalAttemptGrants = []Grant{
	TableGrant("loyal_yield.vault_release_controls", "SELECT"),
	RowLockGrant("loyal_yield.vault_release_controls"),
	TableGrant("loyal_yield.earn_max_withdrawal_claim_attempts", "SELECT"),
	TableGrant("loyal_yield.earn_max_withdrawal_claim_attempts", "INSERT"),
	TableGrant("loyal_yield.earn_max_withdrawal_claim_attempts", "UPDATE"),
}

var ReleaseControlGrants = []Grant{
	TableGrant("loyal_yield.vault_release_controls", "SELECT"),
	RowLockGrant("loyal_yield.vault_release_controls"),
	TableGrant("loyal_yield.backyard_certified_nav", "SELECT"),
	TableGrant("loyal_yield.backyard_confirmed_nav_publications", "SELECT"),
	TableGrant("loyal_yield.earn_max_deposit_quotes", "INSERT"),
}

var WithdrawalStatusGrants = []Grant{
	TableGrant("loyal_yield.backyard_withdrawal_cost_reservations", "SELECT"),
	TableGrant("loyal_yield.backyard_withdrawal_cost_operations", "SELECT"),
	TableGrant("loyal_yield.earn_max_withdrawal_claim_attempts", "SELECT"),
}

func MissingGrants(ctx context.Context, pool *pgxpool.Pool, want []Grant) ([]Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	batch := &pgx.Batch{}
	for _, g := range want {
		batch.Queue(privilegeChecks[g.kind], g.relation, g.privilege)
	}
	results := pool.SendBatch(ctx, batch)
	defer results.Close()
	var missing []Grant
	for _, g := range want {
		var resolved bool
		var granted *bool
		if err := results.QueryRow().Scan(&resolved, &granted); err != nil {
			return nil, fmt.Errorf("check %s: %w", g, err)
		}
		if !resolved {
			return nil, fmt.Errorf("check %s: %w", g, ErrRelationUnresolved)
		}
		if !*granted {
			missing = append(missing, g)
		}
	}
	return missing, nil
}

type GrantStatus uint8

const (
	GrantDenied GrantStatus = iota
	GrantHeld
	GrantError
)

var grantRetryDelay = 250 * time.Millisecond

const grantRetryCap = 2 * time.Second

func CheckGrantStatus(ctx context.Context, pool *pgxpool.Pool, family string, want []Grant) GrantStatus {
	var failure error
	for delay := grantRetryDelay; ; delay = min(2*delay, grantRetryCap) {
		missing, err := MissingGrants(ctx, pool, want)
		if err == nil {
			if len(missing) > 0 {
				slog.Warn(family+" not served by Go: role lacks grants", "missing", missing)
				return GrantDenied
			}
			return GrantHeld
		}
		if failure == nil || ctx.Err() == nil {
			failure = err
		}
		select {
		case <-ctx.Done():
			slog.Error(family+" not served by Go: grant check failed", "error", failure)
			return GrantError
		case <-time.After(delay):
		}
	}
}

func ProbeGrantStatus(ctx context.Context, pool *pgxpool.Pool, family string, want []Grant) GrantStatus {
	missing, err := MissingGrants(ctx, pool, want)
	if err != nil {
		return GrantError
	}
	if len(missing) > 0 {
		slog.Warn(family+" not served by Go: role lacks grants", "missing", missing)
		return GrantDenied
	}
	return GrantHeld
}

func GrantsHeld(ctx context.Context, pool *pgxpool.Pool, family string, want []Grant) bool {
	return CheckGrantStatus(ctx, pool, family, want) == GrantHeld
}
