package fleetexec

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
)

const (
	SourceGrowthReservation  = 8
	SourceMaximumVaultCohort = 16
)

type LookupPlannerConfig struct {
	Cluster, Owner                                        string
	LeaseTTL, TickDeadline, PollInterval, CatalogInterval time.Duration
	GrowthReservation, MaximumVaultCohort                 int
	ReconcileOnly                                         bool
	Facts                                                 *engine.Facts
	OnHealth                                              func(error)
}

type LookupPlanner struct {
	store       *Store
	chain       *chain.Client
	config      LookupPlannerConfig
	gate        chan struct{}
	nextCatalog time.Time
}

func NewLookupPlanner(store *Store, chain *chain.Client, config LookupPlannerConfig) (*LookupPlanner, error) {
	if store == nil || store.pool == nil || chain == nil || config.Cluster == "" || config.Owner == "" || config.LeaseTTL < 10*time.Second || config.LeaseTTL > 5*time.Minute || config.LeaseTTL%time.Second != 0 || config.TickDeadline <= 0 || config.TickDeadline+5*time.Second > config.LeaseTTL || config.PollInterval <= 0 || config.PollInterval > time.Minute || config.CatalogInterval < time.Second || config.CatalogInterval > time.Hour || config.GrowthReservation < 0 || config.GrowthReservation > 256 || config.MaximumVaultCohort < 1 || config.MaximumVaultCohort > 65535 || config.Facts == nil {
		return nil, errors.New("lookup planner configuration invalid")
	}
	return &LookupPlanner{store: store, chain: chain, config: config, gate: make(chan struct{}, 1)}, nil
}

func (p *LookupPlanner) report(err error) {
	if err == nil {
		p.config.Facts.Progress(engine.FamilyLookup)
	}
	if p.config.OnHealth != nil {
		p.config.OnHealth(err)
	}
}

func (p *LookupPlanner) Run(ctx context.Context) error {
	backoff := p.config.PollInterval
	for {
		_, err := p.Tick(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			backoff = min(time.Minute, max(5*time.Second, backoff*2))
		} else {
			backoff = p.config.PollInterval
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (p *LookupPlanner) retireIndependentlyOfPlanning(ctx context.Context, bank int64) (bool, error) {
	if p.config.ReconcileOnly {
		return false, nil
	}
	worked, _, err := p.cleanupTick(ctx, bank)
	return worked, err
}

func (p *LookupPlanner) Tick(ctx context.Context) (worked bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, p.config.TickDeadline)
	defer cancel()
	select {
	case p.gate <- struct{}{}:
		defer func() { <-p.gate }()
	case <-ctx.Done():
		p.report(ctx.Err())
		return false, ctx.Err()
	}
	defer func() {
		if errors.Is(err, chain.ErrBehind) {
			err = nil
		}
		p.report(err)
	}()
	_, _, bank, err := lookupBlockhash(ctx, p.chain)
	if err != nil {
		return false, err
	}
	worked, e := p.retireIndependentlyOfPlanning(ctx, bank)
	if e != nil {
		return worked, e
	}
	if !time.Now().Before(p.nextCatalog) {
		catalogWorked, _, e := p.reconcileLookupCatalog(ctx, bank)
		if e != nil {
			return worked, e
		}
		worked = worked || catalogWorked
		p.nextCatalog = time.Now().Add(p.config.CatalogInterval)
		if catalogWorked {
			p.nextCatalog = time.Now().Add(p.config.PollInterval)
		}
	}
	if !p.config.ReconcileOnly {
		retiredBindings, e := p.store.retireFrozenPreparingBindings(ctx, p.config.Cluster)
		if e != nil {
			return worked, e
		}
		worked = worked || retiredBindings
	}
	candidates, err := p.lookupActivationCandidates(ctx)
	if err != nil {
		return false, err
	}
	for _, c := range candidates {
		snapshot, e := lookupSnapshot(ctx, p.chain, c.table, bank)
		if e != nil {
			return false, e
		}
		e = p.store.ActivateLookupBinding(ctx, c.binding, snapshot)
		if errors.Is(e, errLookupBindingDeferred) {
			continue
		}
		if e != nil {
			return false, e
		}
		worked = true
		break
	}
	if p.config.ReconcileOnly {
		return worked, nil
	}
	vault, e := p.store.nextLookupPlanningVault(ctx, p.config.Cluster)
	if e != nil || vault == 0 {
		return worked, e
	}
	var family lookupPlanningFamily
	err = p.store.pool.QueryRow(ctx, `SELECT id,logical_name,provisioning_authority,payer,COALESCE(active_generation,0),hard_capacity,largest_atomic_expansion,safety_margin FROM loyal_yield.lookup_table_families WHERE cluster=$1 AND kind='vault_shards' AND desired_state='active'`, p.config.Cluster).Scan(&family.id, &family.name, &family.authority, &family.payer, &family.activeGeneration, &family.policy.HardCapacity, &family.policy.LargestAtomicExpansion, &family.policy.SafetyMargin)
	if err == nil {
		family.policy.GrowthReservation = p.config.GrowthReservation
		family.policy.MaximumVaultCohort = p.config.MaximumVaultCohort
		proof, e := p.planningBank(ctx, family.authority, bank)
		if e != nil {
			return worked, e
		}
		if e = p.readPlanningReadiness(ctx, vault, &proof); e != nil {
			return worked, e
		}
		r, e := p.store.LeaseLookupPlanningRequest(ctx, p.config.Cluster, p.config.Owner, p.config.LeaseTTL)
		if e != nil {
			return worked, e
		}
		if r != nil {
			_, e = p.store.planLookupVaultRequest(ctx, *r, family.policy, proof)
			if e != nil {
				if deferErr := p.store.deferLookupPlanningRequest(ctx, *r, engine.ErrorText(e)); deferErr != nil {
					return worked, errors.Join(e, deferErr)
				}
				return worked, e
			}
			worked = true
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return worked, err
	}
	return worked, nil
}

type lookupActivationCandidate struct {
	binding int64
	table   string
}

func (s *Store) retireFrozenPreparingBindings(ctx context.Context, cluster string) (bool, error) {
	retired := false
	err := db.WithTx(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		const where = `FROM loyal_yield.lookup_table_vault_bindings b JOIN loyal_yield.lookup_table_families f ON f.id=b.family_id JOIN loyal_yield.route_lookup_tables t ON t.id=b.route_lookup_table_id WHERE f.cluster=$1 AND f.kind='vault_shards' AND f.desired_state='active' AND b.lifecycle_state IN ('preparing','warming') AND (t.frozen_retired_authority OR t.authority<>f.provisioning_authority OR t.payer<>f.payer OR t.authority=ANY($2) OR t.payer=ANY($2))`
		bindingIDs, err := fleet.QueryLookupIDs(ctx, tx, `SELECT b.id `+where+` ORDER BY b.id LIMIT 256`, cluster, retiredLookupAuthorities)
		if err != nil || len(bindingIDs) == 0 {
			return err
		}
		tableIDs, err := fleet.QueryLookupIDs(ctx, tx, `SELECT DISTINCT b.route_lookup_table_id FROM loyal_yield.lookup_table_vault_bindings b WHERE b.id=ANY($1) ORDER BY b.route_lookup_table_id`, bindingIDs)
		if err != nil {
			return err
		}
		if err = fleet.LockLookupRows(ctx, tx, fleet.LookupLockPlan{
			Bindings: fleet.LookupRows{IDs: bindingIDs},
			Tables:   fleet.LookupRows{IDs: tableIDs},
		}); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE loyal_yield.lookup_table_vault_bindings b SET lifecycle_state='failed',deactivated_at=COALESCE(deactivated_at,clock_timestamp()),updated_at=clock_timestamp() FROM loyal_yield.lookup_table_families f,loyal_yield.route_lookup_tables t WHERE b.id=ANY($1) AND f.id=b.family_id AND t.id=b.route_lookup_table_id AND f.cluster=$2 AND f.kind='vault_shards' AND f.desired_state='active' AND b.lifecycle_state IN ('preparing','warming') AND (t.frozen_retired_authority OR t.authority<>f.provisioning_authority OR t.payer<>f.payer OR t.authority=ANY($3) OR t.payer=ANY($3))`, bindingIDs, cluster, retiredLookupAuthorities)
		if err != nil {
			return err
		}
		retired = tag.RowsAffected() > 0
		return nil
	})
	return retired, err
}

func (p *LookupPlanner) lookupActivationCandidates(ctx context.Context) ([]lookupActivationCandidate, error) {
	rows, err := p.store.pool.Query(ctx, `SELECT b.id,t.table_address FROM loyal_yield.lookup_table_vault_bindings b JOIN loyal_yield.lookup_table_families f ON f.id=b.family_id JOIN loyal_yield.route_lookup_tables t ON t.id=b.route_lookup_table_id JOIN loyal_yield.lookup_table_vault_desired_heads h ON h.family_id=b.family_id AND h.vault_id=b.vault_id AND h.binding_ordinal=b.binding_ordinal AND h.manifest_id=b.manifest_id AND h.desired_revision=b.desired_head_revision WHERE f.cluster=$1 AND f.kind='vault_shards' AND f.desired_state='active' AND b.lifecycle_state IN ('preparing','warming') AND t.generation=f.active_generation AND t.desired_state='active' AND t.status='usable' AND NOT t.frozen_retired_authority AND t.authority=f.provisioning_authority AND t.payer=f.payer AND NOT (t.authority=ANY($3)) AND NOT (t.payer=ANY($3)) AND t.usable_address_count=t.address_count AND t.last_verified_slot IS NOT NULL AND NOT EXISTS(SELECT 1 FROM loyal_yield.lookup_table_operations WHERE route_lookup_table_id=t.id AND operation_state NOT IN ('complete','permanent_failure','cancelled')) AND NOT EXISTS(SELECT 1 FROM loyal_yield.lookup_table_manifest_addresses m WHERE m.manifest_id=b.manifest_id AND NOT EXISTS(SELECT 1 FROM loyal_yield.lookup_table_addresses a WHERE a.route_lookup_table_id=t.id AND a.address=m.address)) ORDER BY b.updated_at,b.id LIMIT $2`, p.config.Cluster, lookupActivationBatch, retiredLookupAuthorities)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []lookupActivationCandidate
	for rows.Next() {
		var c lookupActivationCandidate
		if err = rows.Scan(&c.binding, &c.table); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

const lookupActivationBatch = 8

func (p *LookupPlanner) cleanupTick(ctx context.Context, bank int64) (worked bool, observed uint64, err error) {
	candidate, e := p.store.nextLookupCleanup(ctx, p.config.Cluster)
	if e != nil {
		return worked, observed, e
	}
	if candidate != nil {
		snapshot, e := lookupSnapshot(ctx, p.chain, candidate.intent.TableAddress, bank)
		if e != nil {
			return worked, observed, e
		}
		id, e := p.store.queueLookupCleanup(ctx, *candidate, snapshot)
		if e != nil {
			return worked, observed, e
		}
		worked = worked || id != 0
	}
	return worked, observed, nil
}

func (p *LookupPlanner) planningBank(ctx context.Context, authority string, minSlot int64) (lookupPlanningBank, error) {
	proof := lookupPlanningBank{authority: authority}
	address, err := lookupDerivedAddress(authority, uint64(minSlot))
	if err != nil {
		return proof, err
	}
	first, err := lookupSnapshot(ctx, p.chain, address, minSlot)
	if err != nil {
		return proof, err
	}
	proof.slot = first.Slot
	for _, slot := range first.SlotHashes[:min(16, len(first.SlotHashes))] {
		if slot > uint64(first.Slot) {
			return proof, errors.New("lookup produced slot exceeds finalized bank")
		}
		address, err = lookupDerivedAddress(authority, slot)
		if err != nil {
			return proof, err
		}
		snapshot, e := lookupSnapshot(ctx, p.chain, address, first.Slot)
		if e != nil {
			return proof, e
		}
		proof.slot = max(proof.slot, snapshot.Slot)
		if snapshot.Absent && lookupProducedSlot(snapshot.SlotHashes, slot) {
			proof.reservations = append(proof.reservations, lookupReservation{address: address, recentSlot: slot})
		}
	}
	return proof, nil
}

func (s *Store) deferLookupPlanningRequest(ctx context.Context, r LookupPlanningRequest, reason string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_provisioning_requests SET request_status='failed',next_attempt_at=clock_timestamp()+interval '5 seconds',lease_owner=NULL,lease_expires_at=NULL,error_code='go_planning_hold',error_detail=$4,updated_at=clock_timestamp() WHERE id=$1 AND request_status='planning' AND lease_owner=$2 AND fencing_token=$3 AND lease_expires_at>clock_timestamp()`, r.ID, r.Lease.Owner, r.Lease.FencingToken, reason)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrStaleOwner
	}
	return err
}
