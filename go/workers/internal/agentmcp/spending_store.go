package agentmcp

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrSpendingCapExhausted = errors.New("daily spending cap exhausted")
	ErrBroadcastUncertain   = errors.New("transaction broadcast finality uncertain")
)

type TrustedDestinationRecord struct {
	ID            string    `json:"id"`
	WalletAddress string    `json:"walletAddress"`
	SettingsPDA   string    `json:"settingsPda"`
	Label         string    `json:"label"`
	Address       string    `json:"address"`
	Network       string    `json:"network"`
	PerTxCapUSD   int       `json:"perTxCapUsd"`
	DailyCapUSD   int       `json:"dailyCapUsd"`
	PolicyPDA     *string   `json:"policyPda,omitempty"`
	Status        string    `json:"status"` // pending_signature | active | removed
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type SpendingReservationRecord struct {
	ID             string    `json:"id"`
	GrantID        string    `json:"grantId"`
	WalletAddress  string    `json:"walletAddress"`
	PolicyPDA      string    `json:"policyPda"`
	PolicyKind     string    `json:"policyKind"` // open_spending_cap | trusted_destinations
	IdempotencyKey string    `json:"idempotencyKey"`
	Destination    string    `json:"destination"`
	Chain          string    `json:"chain"`
	AmountRaw      uint64    `json:"amountRaw"`
	Status         string    `json:"status"` // reserved | submitted | confirmed | uncertain | released | failed
	TxSignature    *string   `json:"txSignature,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

func isBudgetHoldingStatus(status string) bool {
	switch status {
	case "reserved", "submitted", "confirmed", "uncertain":
		return true
	default:
		return false
	}
}

// ---------- MemoryStore trusted destinations & spending reservations ----------

func (m *MemoryStore) UpsertTrustedDestination(_ context.Context, rec TrustedDestinationRecord) (TrustedDestinationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trustedDest == nil {
		m.trustedDest = map[string]TrustedDestinationRecord{}
	}
	now := time.Now().UTC()
	if rec.Network == "" {
		rec.Network = "solana"
	}
	if rec.Status == "" {
		rec.Status = "active"
	}
	// Replace existing non-removed destination for same wallet+address+network
	for id, existing := range m.trustedDest {
		if existing.WalletAddress == rec.WalletAddress &&
			strings.EqualFold(existing.Address, rec.Address) &&
			strings.EqualFold(existing.Network, rec.Network) &&
			existing.Status != "removed" {
			rec.ID = id
			rec.CreatedAt = existing.CreatedAt
			rec.UpdatedAt = now
			m.trustedDest[id] = rec
			return rec, nil
		}
	}
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	m.trustedDest[rec.ID] = rec
	return rec, nil
}

func (m *MemoryStore) ListTrustedDestinationsByWallet(_ context.Context, wallet string) ([]TrustedDestinationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []TrustedDestinationRecord
	for _, rec := range m.trustedDest {
		if rec.WalletAddress == wallet && rec.Status != "removed" {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) RemoveTrustedDestination(_ context.Context, wallet, id string, now time.Time) (TrustedDestinationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.trustedDest[id]
	if !ok || (wallet != "" && rec.WalletAddress != wallet) || rec.Status == "removed" {
		return TrustedDestinationRecord{}, ErrNotFound
	}
	rec.Status = "removed"
	rec.UpdatedAt = now.UTC()
	m.trustedDest[id] = rec
	return rec, nil
}

func (m *MemoryStore) ReserveSpendingBudget(_ context.Context, req SpendingReservationRecord, dailyCapRaw uint64, now time.Time) (SpendingReservationRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spendRes == nil {
		m.spendRes = map[string]SpendingReservationRecord{}
	}
	// 1. Idempotent replay check
	for _, existing := range m.spendRes {
		if existing.GrantID == req.GrantID && existing.IdempotencyKey == req.IdempotencyKey {
			return existing, false, nil
		}
	}
	// 2. Atomic rolling-24h cap calculation including reserved & uncertain rows
	cutoff := now.UTC().Add(-24 * time.Hour)
	var used uint64
	for _, existing := range m.spendRes {
		if existing.WalletAddress == req.WalletAddress &&
			existing.PolicyPDA == req.PolicyPDA &&
			isBudgetHoldingStatus(existing.Status) &&
			!existing.CreatedAt.Before(cutoff) {
			used += existing.AmountRaw
		}
	}
	if used+req.AmountRaw > dailyCapRaw {
		return SpendingReservationRecord{}, false, ErrSpendingCapExhausted
	}
	if req.ID == "" {
		req.ID = uuid.NewString()
	}
	if req.CreatedAt.IsZero() {
		req.CreatedAt = now.UTC()
	}
	req.UpdatedAt = now.UTC()
	req.Status = "reserved"
	if req.Chain == "" {
		req.Chain = "solana"
	}
	m.spendRes[req.ID] = req
	return req, true, nil
}

func (m *MemoryStore) GetSpendingReservation(_ context.Context, id string) (SpendingReservationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.spendRes[id]
	if !ok {
		return SpendingReservationRecord{}, ErrNotFound
	}
	return rec, nil
}

func (m *MemoryStore) GetSpendingReservationByIdempotency(_ context.Context, grantID, idempotencyKey string) (SpendingReservationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.spendRes {
		if existing.GrantID == grantID && existing.IdempotencyKey == idempotencyKey {
			return existing, nil
		}
	}
	return SpendingReservationRecord{}, ErrNotFound
}

func (m *MemoryStore) UpdateSpendingReservationStatus(_ context.Context, id, status string, txSig *string, now time.Time) (SpendingReservationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.spendRes[id]
	if !ok {
		return SpendingReservationRecord{}, ErrNotFound
	}
	rec.Status = status
	if txSig != nil {
		v := *txSig
		rec.TxSignature = &v
	}
	rec.UpdatedAt = now.UTC()
	m.spendRes[id] = rec
	return rec, nil
}

func (m *MemoryStore) SumActiveSpendingUsage24h(_ context.Context, wallet, policyPDA string, now time.Time) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := now.UTC().Add(-24 * time.Hour)
	var used uint64
	for _, existing := range m.spendRes {
		if existing.WalletAddress == wallet &&
			(policyPDA == "" || existing.PolicyPDA == policyPDA) &&
			isBudgetHoldingStatus(existing.Status) &&
			!existing.CreatedAt.Before(cutoff) {
			used += existing.AmountRaw
		}
	}
	return used, nil
}

// ---------- PGStore trusted destinations & spending reservations ----------

const trustedDestSelectCols = `
	id::text, wallet_address, settings_pda, label, address, network,
	per_tx_cap_usd, daily_cap_usd, policy_pda, status, created_at, updated_at
`

func scanTrustedDest(row pgx.Row) (TrustedDestinationRecord, error) {
	var out TrustedDestinationRecord
	err := row.Scan(
		&out.ID, &out.WalletAddress, &out.SettingsPDA, &out.Label, &out.Address, &out.Network,
		&out.PerTxCapUSD, &out.DailyCapUSD, &out.PolicyPDA, &out.Status, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return TrustedDestinationRecord{}, ErrNotFound
	}
	return out, err
}

func (p *PGStore) UpsertTrustedDestination(ctx context.Context, rec TrustedDestinationRecord) (TrustedDestinationRecord, error) {
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	if rec.Network == "" {
		rec.Network = "solana"
	}
	if rec.Status == "" {
		rec.Status = "active"
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	return scanTrustedDest(p.pool.QueryRow(ctx, `
		INSERT INTO agent_trusted_destinations (
			id, wallet_address, settings_pda, label, address, network,
			per_tx_cap_usd, daily_cap_usd, policy_pda, status, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (wallet_address, address, network) WHERE status <> 'removed'
		DO UPDATE SET
			label = EXCLUDED.label,
			per_tx_cap_usd = EXCLUDED.per_tx_cap_usd,
			daily_cap_usd = EXCLUDED.daily_cap_usd,
			policy_pda = COALESCE(EXCLUDED.policy_pda, agent_trusted_destinations.policy_pda),
			status = EXCLUDED.status,
			updated_at = EXCLUDED.updated_at
		RETURNING `+trustedDestSelectCols,
		rec.ID, rec.WalletAddress, rec.SettingsPDA, rec.Label, rec.Address, rec.Network,
		rec.PerTxCapUSD, rec.DailyCapUSD, rec.PolicyPDA, rec.Status, rec.CreatedAt, now,
	))
}

func (p *PGStore) ListTrustedDestinationsByWallet(ctx context.Context, wallet string) ([]TrustedDestinationRecord, error) {
	var out []TrustedDestinationRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, qErr := tx.Query(ctx, `
			SELECT `+trustedDestSelectCols+`
			FROM agent_trusted_destinations
			WHERE wallet_address = $1 AND status <> 'removed'
			ORDER BY created_at DESC
		`, wallet)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			rec, sErr := scanTrustedDest(rows)
			if sErr != nil {
				return sErr
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) RemoveTrustedDestination(ctx context.Context, wallet, id string, now time.Time) (TrustedDestinationRecord, error) {
	return scanTrustedDest(p.pool.QueryRow(ctx, `
		UPDATE agent_trusted_destinations
		SET status = 'removed', updated_at = $3
		WHERE id = $1 AND wallet_address = $2 AND status <> 'removed'
		RETURNING `+trustedDestSelectCols,
		id, wallet, now.UTC(),
	))
}

const spendResSelectCols = `
	id::text, grant_id::text, wallet_address, policy_pda, policy_kind,
	idempotency_key, destination, chain, amount_raw, status, tx_signature,
	created_at, updated_at
`

func scanSpendingReservation(row pgx.Row) (SpendingReservationRecord, error) {
	var (
		out    SpendingReservationRecord
		amtRaw int64
	)
	err := row.Scan(
		&out.ID, &out.GrantID, &out.WalletAddress, &out.PolicyPDA, &out.PolicyKind,
		&out.IdempotencyKey, &out.Destination, &out.Chain, &amtRaw, &out.Status, &out.TxSignature,
		&out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return SpendingReservationRecord{}, ErrNotFound
	}
	if err != nil {
		return SpendingReservationRecord{}, err
	}
	out.AmountRaw = uint64(amtRaw)
	return out, nil
}

func (p *PGStore) ReserveSpendingBudget(ctx context.Context, req SpendingReservationRecord, dailyCapRaw uint64, now time.Time) (SpendingReservationRecord, bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return SpendingReservationRecord{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Serialize concurrent spending cap reservations per (wallet, policy_pda)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, req.WalletAddress+":"+req.PolicyPDA); err != nil {
		return SpendingReservationRecord{}, false, err
	}

	// 1. Idempotent replay lookup
	existing, err := scanSpendingReservation(tx.QueryRow(ctx, `
		SELECT `+spendResSelectCols+`
		FROM agent_spending_reservations
		WHERE grant_id = $1 AND idempotency_key = $2
	`, req.GrantID, req.IdempotencyKey))
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return SpendingReservationRecord{}, false, err
	}

	// 2. Sum active rolling-24h reservations (reserved, submitted, confirmed, uncertain)
	var used int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_raw), 0)::bigint
		FROM agent_spending_reservations
		WHERE wallet_address = $1
		  AND policy_pda = $2
		  AND status IN ('reserved', 'submitted', 'confirmed', 'uncertain')
		  AND created_at >= $3
	`, req.WalletAddress, req.PolicyPDA, now.UTC().Add(-24*time.Hour)).Scan(&used); err != nil {
		return SpendingReservationRecord{}, false, err
	}
	if uint64(used)+req.AmountRaw > dailyCapRaw {
		return SpendingReservationRecord{}, false, ErrSpendingCapExhausted
	}

	if req.ID == "" {
		req.ID = uuid.NewString()
	}
	if req.Chain == "" {
		req.Chain = "solana"
	}
	ts := now.UTC()
	created, err := scanSpendingReservation(tx.QueryRow(ctx, `
		INSERT INTO agent_spending_reservations (
			id, grant_id, wallet_address, policy_pda, policy_kind,
			idempotency_key, destination, chain, amount_raw, status, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'reserved',$10,$10)
		RETURNING `+spendResSelectCols,
		req.ID, req.GrantID, req.WalletAddress, req.PolicyPDA, req.PolicyKind,
		req.IdempotencyKey, req.Destination, req.Chain, int64(req.AmountRaw), ts,
	))
	if err != nil {
		return SpendingReservationRecord{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SpendingReservationRecord{}, false, err
	}
	return created, true, nil
}

func (p *PGStore) GetSpendingReservation(ctx context.Context, id string) (SpendingReservationRecord, error) {
	var out SpendingReservationRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var qErr error
		out, qErr = scanSpendingReservation(tx.QueryRow(ctx, `
			SELECT `+spendResSelectCols+`
			FROM agent_spending_reservations
			WHERE id = $1
		`, id))
		return qErr
	})
	return out, err
}

func (p *PGStore) GetSpendingReservationByIdempotency(ctx context.Context, grantID, idempotencyKey string) (SpendingReservationRecord, error) {
	var out SpendingReservationRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var qErr error
		out, qErr = scanSpendingReservation(tx.QueryRow(ctx, `
			SELECT `+spendResSelectCols+`
			FROM agent_spending_reservations
			WHERE grant_id = $1 AND idempotency_key = $2
		`, grantID, idempotencyKey))
		return qErr
	})
	return out, err
}

func (p *PGStore) UpdateSpendingReservationStatus(ctx context.Context, id, status string, txSig *string, now time.Time) (SpendingReservationRecord, error) {
	return scanSpendingReservation(p.pool.QueryRow(ctx, `
		UPDATE agent_spending_reservations
		SET status = $2,
		    tx_signature = COALESCE($3, tx_signature),
		    updated_at = $4
		WHERE id = $1
		RETURNING `+spendResSelectCols,
		id, status, txSig, now.UTC(),
	))
}

func (p *PGStore) SumActiveSpendingUsage24h(ctx context.Context, wallet, policyPDA string, now time.Time) (uint64, error) {
	var used int64
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if policyPDA == "" {
			return tx.QueryRow(ctx, `
				SELECT COALESCE(SUM(amount_raw), 0)::bigint
				FROM agent_spending_reservations
				WHERE wallet_address = $1
				  AND status IN ('reserved', 'submitted', 'confirmed', 'uncertain')
				  AND created_at >= $2
			`, wallet, now.UTC().Add(-24*time.Hour)).Scan(&used)
		}
		return tx.QueryRow(ctx, `
			SELECT COALESCE(SUM(amount_raw), 0)::bigint
			FROM agent_spending_reservations
			WHERE wallet_address = $1
			  AND policy_pda = $2
			  AND status IN ('reserved', 'submitted', 'confirmed', 'uncertain')
			  AND created_at >= $3
		`, wallet, policyPDA, now.UTC().Add(-24*time.Hour)).Scan(&used)
	})
	if err != nil {
		return 0, err
	}
	return uint64(used), nil
}
