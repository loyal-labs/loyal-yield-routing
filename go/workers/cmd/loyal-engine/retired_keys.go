package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
)

const (
	retiredKeyPollInterval = time.Minute
	retiredKeyPollBudget   = 15 * time.Second
	retiredKeyHistoryLimit = 20
	retiredKeyMaxPages     = 50
)

var retiredMonitoredKeys = []solana.PublicKey{
	earnprep.RetiredCompromisedRouterSigner,
	earnprep.CompromisedLegacyAuthority,
}

type retiredKeyChain interface {
	Accounts(ctx context.Context, keys []solana.PublicKey, commitment rpc.CommitmentType, minContextSlot uint64) (uint64, []*chain.Account, error)
	History(ctx context.Context, address solana.PublicKey, limit int, before solana.Signature, commitment rpc.CommitmentType, minContextSlot uint64) ([]chain.Signed, error)
}

type retiredKeyCursor struct {
	initialized       bool
	baselineFailed    bool
	highWaterSlot     uint64
	seenAtOrAboveSlot map[string]struct{}
}

type retiredKeyMonitor struct {
	chain       retiredKeyChain
	countLegacy func(context.Context, []string) (int, error)
	facts       *engine.Facts
	keys        []solana.PublicKey
	interval    time.Duration
	startedAt   time.Time
	startupSlot uint64
	cursors     map[solana.PublicKey]*retiredKeyCursor
}

func newRetiredKeyMonitorLane(families []engine.Family, cluster *chain.Client, yieldPool *pgxpool.Pool, facts *engine.Facts) engine.Lane {
	if !slices.Contains(families, engine.FamilyFleet) || cluster == nil || facts == nil {
		return nil
	}
	var countLegacy func(context.Context, []string) (int, error)
	if yieldPool != nil {
		countLegacy = func(ctx context.Context, signers []string) (int, error) {
			var count int
			err := yieldPool.QueryRow(ctx, `
				SELECT COUNT(DISTINCT settings)
				FROM loyal_yield.route_policies
				WHERE active = TRUE
				  AND vault_index = $1
				  AND delegated_signers && $2::text[]`,
				int16(earnprep.EarnVaultIndex), signers).Scan(&count)
			return count, err
		}
	}
	return newRetiredKeyMonitor(cluster, countLegacy, facts, retiredMonitoredKeys, retiredKeyPollInterval)
}

func newRetiredKeyMonitor(cluster retiredKeyChain, countLegacy func(context.Context, []string) (int, error), facts *engine.Facts, keys []solana.PublicKey, interval time.Duration) *retiredKeyMonitor {
	pubkeys := make([]string, len(keys))
	cursors := make(map[solana.PublicKey]*retiredKeyCursor, len(keys))
	for i, key := range keys {
		pubkeys[i] = key.String()
		cursors[key] = &retiredKeyCursor{}
	}
	facts.SeedRetiredKeySeries(pubkeys...)
	return &retiredKeyMonitor{
		chain:       cluster,
		countLegacy: countLegacy,
		facts:       facts,
		keys:        keys,
		interval:    interval,
		startedAt:   time.Now().UTC(),
		cursors:     cursors,
	}
}

// Run polls retired compromised key balances, new transaction signatures, and
// remaining legacy Earn policy accounts. Transient read errors are logged and
// never stop sibling engine lanes.
func (m *retiredKeyMonitor) Run(ctx context.Context) error {
	m.pollOnce(ctx)
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		m.pollOnce(ctx)
	}
}

func (m *retiredKeyMonitor) pollOnce(ctx context.Context) {
	pollCtx, cancel := context.WithTimeout(ctx, retiredKeyPollBudget)
	defer cancel()
	if err := m.poll(pollCtx); err != nil && ctx.Err() == nil {
		slog.Warn("retired key monitor poll incomplete", "error", engine.ErrorText(err))
	}
}

func (m *retiredKeyMonitor) poll(ctx context.Context) error {
	var firstErr error
	if len(m.keys) > 0 && m.chain != nil {
		if slot, accounts, err := m.chain.Accounts(ctx, m.keys, rpc.CommitmentConfirmed, 0); err != nil {
			firstErr = err
		} else {
			if m.startupSlot == 0 && slot > 0 {
				m.startupSlot = slot
			}
			for i, key := range m.keys {
				var lamports uint64
				if i < len(accounts) && accounts[i] != nil {
					lamports = accounts[i].Lamports
				}
				m.facts.RetiredKeyBalance(key.String(), lamports)
			}
		}

		for _, key := range m.keys {
			if err := m.pollKeyHistory(ctx, key); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}

	if m.countLegacy != nil {
		signers := make([]string, len(m.keys))
		for i, key := range m.keys {
			signers[i] = key.String()
		}
		count, err := m.countLegacy(ctx, signers)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			m.facts.RetailLegacyPolicyUsersRemaining(count)
		}
	}
	return firstErr
}

func (m *retiredKeyMonitor) pollKeyHistory(ctx context.Context, key solana.PublicKey) error {
	cursor := m.cursors[key]
	if cursor == nil {
		cursor = &retiredKeyCursor{}
		m.cursors[key] = cursor
	}

	if !cursor.initialized {
		return m.seedOrRecoverHistory(ctx, key, cursor)
	}

	oldHighWater := cursor.highWaterSlot
	oldSeen := cursor.seenAtOrAboveSlot

	var candidates []chain.Signed
	var before solana.Signature
	for pageNum := 0; pageNum < retiredKeyMaxPages; pageNum++ {
		page, err := m.chain.History(ctx, key, retiredKeyHistoryLimit, before, rpc.CommitmentConfirmed, 0)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		reachedOlderSlot := false
		for _, row := range page {
			if row.Slot < oldHighWater {
				reachedOlderSlot = true
				break
			}
			candidates = append(candidates, row)
		}
		if reachedOlderSlot || len(page) < retiredKeyHistoryLimit {
			break
		}
		nextBefore := page[len(page)-1].Signature
		if nextBefore.IsZero() || nextBefore == before {
			break
		}
		before = nextBefore
	}

	batchSeen := make(map[string]struct{}, len(candidates))
	newHighWater := oldHighWater
	newCount := 0
	for _, row := range candidates {
		if row.Slot > newHighWater {
			newHighWater = row.Slot
		}
		sig := row.Signature.String()
		if _, dup := batchSeen[sig]; dup {
			continue
		}
		batchSeen[sig] = struct{}{}
		if _, seen := oldSeen[sig]; seen {
			continue
		}
		newCount++
	}

	nextSeen := make(map[string]struct{})
	if newHighWater == oldHighWater {
		for sig := range oldSeen {
			nextSeen[sig] = struct{}{}
		}
	}
	for _, row := range candidates {
		if row.Slot == newHighWater {
			nextSeen[row.Signature.String()] = struct{}{}
		}
	}

	cursor.highWaterSlot = newHighWater
	cursor.seenAtOrAboveSlot = nextSeen
	if newCount > 0 {
		m.facts.RetiredKeyTransactionsAdd(key.String(), newCount)
	}
	return nil
}

func (m *retiredKeyMonitor) seedOrRecoverHistory(ctx context.Context, key solana.PublicKey, cursor *retiredKeyCursor) error {
	var fetched []chain.Signed
	var before solana.Signature
	var topSlot uint64
	for pageNum := 0; pageNum < retiredKeyMaxPages; pageNum++ {
		page, err := m.chain.History(ctx, key, retiredKeyHistoryLimit, before, rpc.CommitmentConfirmed, 0)
		if err != nil {
			cursor.baselineFailed = true
			return err
		}
		if len(page) == 0 {
			break
		}
		if pageNum == 0 {
			for _, row := range page {
				if row.Slot > topSlot {
					topSlot = row.Slot
				}
			}
		}
		stop := false
		for _, row := range page {
			if row.Slot > topSlot {
				topSlot = row.Slot
			}
			fetched = append(fetched, row)
			if !cursor.baselineFailed {
				if row.Slot < topSlot {
					stop = true
					break
				}
				continue
			}
			if row.BlockTime != nil {
				if row.BlockTime.Before(m.startedAt) {
					stop = true
					break
				}
			} else if m.startupSlot > 0 && row.Slot <= m.startupSlot {
				stop = true
				break
			}
		}
		if stop || len(page) < retiredKeyHistoryLimit {
			break
		}
		nextBefore := page[len(page)-1].Signature
		if nextBefore.IsZero() || nextBefore == before {
			break
		}
		before = nextBefore
	}

	seenAtTop := make(map[string]struct{})
	batchSeen := make(map[string]struct{}, len(fetched))
	newCount := 0
	for _, row := range fetched {
		sig := row.Signature.String()
		if _, dup := batchSeen[sig]; dup {
			continue
		}
		batchSeen[sig] = struct{}{}
		if row.Slot == topSlot {
			seenAtTop[sig] = struct{}{}
		}
		if cursor.baselineFailed {
			if row.BlockTime != nil {
				if !row.BlockTime.Before(m.startedAt) {
					newCount++
				}
			} else if m.startupSlot > 0 && row.Slot > m.startupSlot {
				newCount++
			}
		}
	}

	cursor.initialized = true
	cursor.baselineFailed = false
	cursor.highWaterSlot = topSlot
	cursor.seenAtOrAboveSlot = seenAtTop
	if newCount > 0 {
		m.facts.RetiredKeyTransactionsAdd(key.String(), newCount)
	}
	return nil
}
