package agentmcp

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	PolicyKindInternalTransfer    = "internal_transfer"
	PolicyKindEarnMaxVoltr        = "earn_max_voltr"
	PolicyKindOpenSpendingCap     = "open_spending_cap"
	PolicyKindTrustedDestinations = "trusted_destinations"

	ExitReservationTTL = 15 * time.Minute
)

type SquadsPolicyRecord struct {
	ID                string         `json:"id"`
	WalletAddress     string         `json:"walletAddress"`
	SettingsPDA       string         `json:"settingsPda"`
	PolicyKind        string         `json:"policyKind"`
	PolicyPDA         string         `json:"policyPda"`
	PolicySeed        uint64         `json:"policySeed"`
	CoSignerPubkey    string         `json:"cosignerPubkey"`
	KMSKeyAlias       string         `json:"kmsKeyAlias"`
	Status            string         `json:"status"` // pending_signature | active | revoked
	Config            map[string]any `json:"config,omitempty"`
	CreateTxSignature *string        `json:"createTxSignature,omitempty"`
	RevokeTxSignature *string        `json:"revokeTxSignature,omitempty"`
	ExpiresAt         *time.Time     `json:"expiresAt,omitempty"`
	CreatedAt         time.Time      `json:"createdAt"`
	UpdatedAt         time.Time      `json:"updatedAt"`
	RevokedAt         *time.Time     `json:"revokedAt,omitempty"`
}

type InternalMoveRecord struct {
	ID                 string         `json:"id"`
	GrantID            string         `json:"grantId"`
	WalletAddress      string         `json:"walletAddress"`
	SettingsPDA        string         `json:"settingsPda"`
	IdempotencyKey     string         `json:"idempotencyKey"`
	Action             string         `json:"action"` // move | claim_earn_max
	FromVault          int            `json:"fromVault"`
	ToVault            int            `json:"toVault"`
	AmountRaw          uint64         `json:"amountRaw"`
	EntryFeeBps        int            `json:"entryFeeBps"`
	EntryFeeUSD        string         `json:"entryFeeUsd"`
	BreakEvenDays      int            `json:"breakEvenDays"`
	Status             string         `json:"status"` // reserved | awaiting_earn_handoff | submitted | completed | failed | refused
	TxSignature        *string        `json:"txSignature,omitempty"`
	HandoffTxSignature *string        `json:"handoffTxSignature,omitempty"`
	RefusalCode        *string        `json:"refusalCode,omitempty"`
	Detail             map[string]any `json:"detail,omitempty"`
	CreatedAt          time.Time      `json:"createdAt"`
	UpdatedAt          time.Time      `json:"updatedAt"`
}

type VaultExitReservation struct {
	ID            string    `json:"id"`
	WalletAddress string    `json:"walletAddress"`
	SettingsPDA   string    `json:"settingsPda"`
	Vault1Address string    `json:"vault1Address"`
	MoveID        string    `json:"moveId"`
	AmountRaw     uint64    `json:"amountRaw"`
	TargetVault   int       `json:"targetVault"`
	Status        string    `json:"status"` // active | unwound | completed | released | expired
	ExpiresAt     time.Time `json:"expiresAt"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// ---------- MemoryStore policy, internal move & exit reservation methods ----------

func (m *MemoryStore) UpsertSquadsPolicy(_ context.Context, rec SquadsPolicyRecord) (SquadsPolicyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.policies == nil {
		m.policies = map[string]SquadsPolicyRecord{}
	}
	now := time.Now().UTC()
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	if rec.Status == "" {
		rec.Status = "pending_signature"
	}
	m.policies[rec.PolicyPDA] = rec
	return rec, nil
}

func (m *MemoryStore) ListSquadsPoliciesByWallet(_ context.Context, wallet string) ([]SquadsPolicyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SquadsPolicyRecord
	for _, rec := range m.policies {
		if rec.WalletAddress == wallet {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateSquadsPolicyStatus(_ context.Context, wallet, policyPDA, status string, txSig *string, now time.Time) (SquadsPolicyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.policies[policyPDA]
	if !ok || (wallet != "" && rec.WalletAddress != wallet) {
		return SquadsPolicyRecord{}, ErrNotFound
	}
	rec.Status = status
	t := now.UTC()
	rec.UpdatedAt = t
	if status == "active" && txSig != nil {
		v := *txSig
		rec.CreateTxSignature = &v
	}
	if status == "revoked" {
		rec.RevokedAt = &t
		if txSig != nil {
			v := *txSig
			rec.RevokeTxSignature = &v
		}
	}
	m.policies[policyPDA] = rec
	return rec, nil
}

func (m *MemoryStore) CreateOrGetInternalMove(_ context.Context, move InternalMoveRecord) (InternalMoveRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.moves == nil {
		m.moves = map[string]InternalMoveRecord{}
	}
	for _, existing := range m.moves {
		if existing.GrantID == move.GrantID && existing.IdempotencyKey == move.IdempotencyKey {
			return existing, false, nil
		}
	}
	now := time.Now().UTC()
	if move.ID == "" {
		move.ID = uuid.NewString()
	}
	if move.CreatedAt.IsZero() {
		move.CreatedAt = now
	}
	move.UpdatedAt = now
	if move.Status == "" {
		move.Status = "reserved"
	}
	m.moves[move.ID] = move
	return move, true, nil
}

func (m *MemoryStore) GetInternalMove(_ context.Context, id string) (InternalMoveRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.moves[id]
	if !ok {
		return InternalMoveRecord{}, ErrNotFound
	}
	return mv, nil
}

func (m *MemoryStore) ListRecentInternalMovesByWallet(_ context.Context, wallet string, since time.Time) ([]InternalMoveRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []InternalMoveRecord
	for _, mv := range m.moves {
		if mv.WalletAddress == wallet && !mv.CreatedAt.Before(since) {
			out = append(out, mv)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) UpdateInternalMoveStatus(_ context.Context, id, status string, txSig, handoffSig, refusalCode *string, now time.Time) (InternalMoveRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mv, ok := m.moves[id]
	if !ok {
		return InternalMoveRecord{}, ErrNotFound
	}
	mv.Status = status
	if txSig != nil {
		v := *txSig
		mv.TxSignature = &v
	}
	if handoffSig != nil {
		v := *handoffSig
		mv.HandoffTxSignature = &v
	}
	if refusalCode != nil {
		v := *refusalCode
		mv.RefusalCode = &v
	}
	mv.UpdatedAt = now.UTC()
	m.moves[id] = mv
	return mv, nil
}

func (m *MemoryStore) CreateVaultExitReservation(_ context.Context, res VaultExitReservation) (VaultExitReservation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.exitRes == nil {
		m.exitRes = map[string]VaultExitReservation{}
	}
	now := time.Now().UTC()
	if res.ID == "" {
		res.ID = uuid.NewString()
	}
	if res.CreatedAt.IsZero() {
		res.CreatedAt = now
	}
	res.UpdatedAt = now
	if res.Status == "" {
		res.Status = "active"
	}
	m.exitRes[res.ID] = res
	return res, nil
}

func (m *MemoryStore) HasActiveVaultExitReservation(_ context.Context, vault1Address string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, res := range m.exitRes {
		if res.Vault1Address == vault1Address && (res.Status == "active" || res.Status == "unwound") && now.Before(res.ExpiresAt) {
			return true, nil
		}
	}
	return false, nil
}

func (m *MemoryStore) UpdateVaultExitReservationStatus(_ context.Context, id, status string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	res, ok := m.exitRes[id]
	if !ok {
		return ErrNotFound
	}
	res.Status = status
	res.UpdatedAt = now.UTC()
	m.exitRes[id] = res
	return nil
}

// ---------- PGStore policy, internal move & exit reservation methods ----------

func scanSquadsPolicy(row pgx.Row) (SquadsPolicyRecord, error) {
	var (
		out    SquadsPolicyRecord
		seed   int64
		cfgRaw []byte
	)
	err := row.Scan(
		&out.ID, &out.WalletAddress, &out.SettingsPDA, &out.PolicyKind,
		&out.PolicyPDA, &seed, &out.CoSignerPubkey, &out.KMSKeyAlias,
		&out.Status, &cfgRaw, &out.CreateTxSignature, &out.RevokeTxSignature,
		&out.ExpiresAt, &out.CreatedAt, &out.UpdatedAt, &out.RevokedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return SquadsPolicyRecord{}, ErrNotFound
	}
	if err != nil {
		return SquadsPolicyRecord{}, err
	}
	out.PolicySeed = uint64(seed)
	_ = json.Unmarshal(cfgRaw, &out.Config)
	return out, nil
}

const squadsPolicySelectCols = `
	id::text, wallet_address, settings_pda, policy_kind,
	policy_pda, policy_seed, cosigner_pubkey, kms_key_alias,
	status, config_json, create_tx_signature, revoke_tx_signature,
	expires_at, created_at, updated_at, revoked_at
`

func (p *PGStore) UpsertSquadsPolicy(ctx context.Context, rec SquadsPolicyRecord) (SquadsPolicyRecord, error) {
	if rec.ID == "" {
		rec.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.Status == "" {
		rec.Status = "pending_signature"
	}
	cfgRaw, _ := json.Marshal(rec.Config)
	if len(cfgRaw) == 0 || string(cfgRaw) == "null" {
		cfgRaw = []byte("{}")
	}
	return scanSquadsPolicy(p.pool.QueryRow(ctx, `
		INSERT INTO agent_squads_policies (
			id, wallet_address, settings_pda, policy_kind,
			policy_pda, policy_seed, cosigner_pubkey, kms_key_alias,
			status, config_json, expires_at, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (policy_pda) DO UPDATE SET
			status = EXCLUDED.status,
			config_json = EXCLUDED.config_json,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
		RETURNING `+squadsPolicySelectCols,
		rec.ID, rec.WalletAddress, rec.SettingsPDA, rec.PolicyKind,
		rec.PolicyPDA, int64(rec.PolicySeed), rec.CoSignerPubkey, rec.KMSKeyAlias,
		rec.Status, cfgRaw, rec.ExpiresAt, rec.CreatedAt, now,
	))
}

func (p *PGStore) ListSquadsPoliciesByWallet(ctx context.Context, wallet string) ([]SquadsPolicyRecord, error) {
	var out []SquadsPolicyRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+squadsPolicySelectCols+`
			FROM agent_squads_policies
			WHERE wallet_address = $1
			ORDER BY created_at DESC
		`, wallet)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, sErr := scanSquadsPolicy(rows)
			if sErr != nil {
				return sErr
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) UpdateSquadsPolicyStatus(ctx context.Context, wallet, policyPDA, status string, txSig *string, now time.Time) (SquadsPolicyRecord, error) {
	return scanSquadsPolicy(p.pool.QueryRow(ctx, `
		UPDATE agent_squads_policies
		SET status = $3,
		    create_tx_signature = CASE WHEN $3 = 'active' THEN COALESCE($4, create_tx_signature) ELSE create_tx_signature END,
		    revoke_tx_signature = CASE WHEN $3 = 'revoked' THEN COALESCE($4, revoke_tx_signature) ELSE revoke_tx_signature END,
		    revoked_at = CASE WHEN $3 = 'revoked' THEN COALESCE(revoked_at, $5) ELSE revoked_at END,
		    updated_at = $5
		WHERE policy_pda = $1 AND ($2 = '' OR wallet_address = $2)
		RETURNING `+squadsPolicySelectCols,
		policyPDA, wallet, status, txSig, now.UTC(),
	))
}

func scanInternalMove(row pgx.Row) (InternalMoveRecord, error) {
	var (
		out    InternalMoveRecord
		amt    int64
		detRaw []byte
	)
	err := row.Scan(
		&out.ID, &out.GrantID, &out.WalletAddress, &out.SettingsPDA,
		&out.IdempotencyKey, &out.Action, &out.FromVault, &out.ToVault,
		&amt, &out.EntryFeeBps, &out.EntryFeeUSD, &out.BreakEvenDays,
		&out.Status, &out.TxSignature, &out.HandoffTxSignature, &out.RefusalCode,
		&detRaw, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return InternalMoveRecord{}, ErrNotFound
	}
	if err != nil {
		return InternalMoveRecord{}, err
	}
	out.AmountRaw = uint64(amt)
	_ = json.Unmarshal(detRaw, &out.Detail)
	return out, nil
}

const internalMoveSelectCols = `
	id::text, grant_id::text, wallet_address, settings_pda,
	idempotency_key, action, from_vault, to_vault,
	amount_raw, entry_fee_bps, entry_fee_usd, break_even_days,
	status, tx_signature, handoff_tx_signature, refusal_code,
	detail_json, created_at, updated_at
`

func (p *PGStore) CreateOrGetInternalMove(ctx context.Context, mv InternalMoveRecord) (InternalMoveRecord, bool, error) {
	if mv.ID == "" {
		mv.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if mv.CreatedAt.IsZero() {
		mv.CreatedAt = now
	}
	if mv.Status == "" {
		mv.Status = "reserved"
	}
	detRaw, _ := json.Marshal(mv.Detail)
	if len(detRaw) == 0 || string(detRaw) == "null" {
		detRaw = []byte("{}")
	}
	inserted, err := scanInternalMove(p.pool.QueryRow(ctx, `
		INSERT INTO agent_internal_moves (
			id, grant_id, wallet_address, settings_pda,
			idempotency_key, action, from_vault, to_vault,
			amount_raw, entry_fee_bps, entry_fee_usd, break_even_days,
			status, detail_json, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT (grant_id, idempotency_key) DO NOTHING
		RETURNING `+internalMoveSelectCols,
		mv.ID, mv.GrantID, mv.WalletAddress, mv.SettingsPDA,
		mv.IdempotencyKey, mv.Action, mv.FromVault, mv.ToVault,
		int64(mv.AmountRaw), mv.EntryFeeBps, mv.EntryFeeUSD, mv.BreakEvenDays,
		mv.Status, detRaw, mv.CreatedAt, now,
	))
	if err == nil {
		return inserted, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return InternalMoveRecord{}, false, err
	}
	existing, err := scanInternalMove(p.pool.QueryRow(ctx, `
		SELECT `+internalMoveSelectCols+`
		FROM agent_internal_moves
		WHERE grant_id = $1 AND idempotency_key = $2
	`, mv.GrantID, mv.IdempotencyKey))
	return existing, false, err
}

func (p *PGStore) GetInternalMove(ctx context.Context, id string) (InternalMoveRecord, error) {
	var out InternalMoveRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var sErr error
		out, sErr = scanInternalMove(tx.QueryRow(ctx, `
			SELECT `+internalMoveSelectCols+`
			FROM agent_internal_moves
			WHERE id = $1
		`, id))
		return sErr
	})
	return out, err
}

func (p *PGStore) ListRecentInternalMovesByWallet(ctx context.Context, wallet string, since time.Time) ([]InternalMoveRecord, error) {
	var out []InternalMoveRecord
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+internalMoveSelectCols+`
			FROM agent_internal_moves
			WHERE wallet_address = $1 AND created_at >= $2
			ORDER BY created_at DESC
		`, wallet, since.UTC())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			mv, sErr := scanInternalMove(rows)
			if sErr != nil {
				return sErr
			}
			out = append(out, mv)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) UpdateInternalMoveStatus(ctx context.Context, id, status string, txSig, handoffSig, refusalCode *string, now time.Time) (InternalMoveRecord, error) {
	return scanInternalMove(p.pool.QueryRow(ctx, `
		UPDATE agent_internal_moves
		SET status = $2,
		    tx_signature = COALESCE($3, tx_signature),
		    handoff_tx_signature = COALESCE($4, handoff_tx_signature),
		    refusal_code = COALESCE($5, refusal_code),
		    updated_at = $6
		WHERE id = $1
		RETURNING `+internalMoveSelectCols,
		id, status, txSig, handoffSig, refusalCode, now.UTC(),
	))
}

func (p *PGStore) CreateVaultExitReservation(ctx context.Context, res VaultExitReservation) (VaultExitReservation, error) {
	if res.ID == "" {
		res.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if res.CreatedAt.IsZero() {
		res.CreatedAt = now
	}
	if res.Status == "" {
		res.Status = "active"
	}
	err := p.pool.QueryRow(ctx, `
		INSERT INTO agent_vault_exit_reservations (
			id, wallet_address, settings_pda, vault1_address,
			move_id, amount_raw, target_vault, status, expires_at, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		RETURNING id::text, created_at, updated_at
	`, res.ID, res.WalletAddress, res.SettingsPDA, res.Vault1Address,
		res.MoveID, int64(res.AmountRaw), res.TargetVault, res.Status, res.ExpiresAt, res.CreatedAt, now).
		Scan(&res.ID, &res.CreatedAt, &res.UpdatedAt)
	return res, err
}

func (p *PGStore) HasActiveVaultExitReservation(ctx context.Context, vault1Address string, now time.Time) (bool, error) {
	var held bool
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM agent_vault_exit_reservations
				WHERE vault1_address = $1
				  AND status IN ('active', 'unwound')
				  AND expires_at > $2
			)
		`, vault1Address, now.UTC()).Scan(&held)
	})
	return held, err
}

func (p *PGStore) UpdateVaultExitReservationStatus(ctx context.Context, id, status string, now time.Time) error {
	_, err := p.pool.Exec(ctx, `
		UPDATE agent_vault_exit_reservations
		SET status = $2, updated_at = $3
		WHERE id = $1
	`, id, status, now.UTC())
	return err
}
