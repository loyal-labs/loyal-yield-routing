package agentmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const (
	QuoteTTL          = 90 * time.Second
	ApprovalIntentTTL = 10 * time.Minute
)

type SerializedAccountMeta struct {
	Pubkey     string `json:"pubkey"`
	IsSigner   bool   `json:"isSigner"`
	IsWritable bool   `json:"isWritable"`
}

type SerializedInstruction struct {
	ProgramID  string                  `json:"programId"`
	Accounts   []SerializedAccountMeta `json:"accounts"`
	DataBase64 string                  `json:"dataBase64"`
}

func SerializeInstructions(ixs []squads.Instruction) []SerializedInstruction {
	out := make([]SerializedInstruction, 0, len(ixs))
	for _, ix := range ixs {
		accs := make([]SerializedAccountMeta, 0, len(ix.Accounts))
		for _, a := range ix.Accounts {
			accs = append(accs, SerializedAccountMeta{
				Pubkey:     a.PublicKey.String(),
				IsSigner:   a.IsSigner,
				IsWritable: a.IsWritable,
			})
		}
		out = append(out, SerializedInstruction{
			ProgramID:  ix.ProgramID.String(),
			Accounts:   accs,
			DataBase64: base64.StdEncoding.EncodeToString(ix.Data),
		})
	}
	return out
}

func DeserializeInstructions(in []SerializedInstruction) ([]squads.Instruction, error) {
	out := make([]squads.Instruction, 0, len(in))
	for i, s := range in {
		pid, err := solana.PublicKeyFromBase58(strings.TrimSpace(s.ProgramID))
		if err != nil {
			return nil, fmt.Errorf("instruction %d invalid program_id: %w", i, err)
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s.DataBase64))
		if err != nil {
			return nil, fmt.Errorf("instruction %d invalid data_base64: %w", i, err)
		}
		accs := make([]solana.AccountMeta, 0, len(s.Accounts))
		for j, a := range s.Accounts {
			pk, err := solana.PublicKeyFromBase58(strings.TrimSpace(a.Pubkey))
			if err != nil {
				return nil, fmt.Errorf("instruction %d account %d invalid pubkey: %w", i, j, err)
			}
			accs = append(accs, solana.AccountMeta{
				PublicKey:  pk,
				IsSigner:   a.IsSigner,
				IsWritable: a.IsWritable,
			})
		}
		out = append(out, squads.Instruction{
			ProgramID: pid,
			Accounts:  accs,
			Data:      data,
		})
	}
	return out, nil
}

type AgentQuote struct {
	ID            string          `json:"id"`
	GrantID       string          `json:"grantId"`
	WalletAddress string          `json:"walletAddress"`
	SettingsPDA   string          `json:"settingsPda"`
	Kind          string          `json:"kind"` // withdraw | bridge | swap
	QuoteJSON     json.RawMessage `json:"quoteJson"`
	ExpiresAt     time.Time       `json:"expiresAt"`
	ConsumedAt    *time.Time      `json:"consumedAt,omitempty"`
	CreatedAt     time.Time       `json:"createdAt"`
}

type IntentMetadata struct {
	RecipientLabel    string                  `json:"recipientLabel,omitempty"`
	RecipientAddress  string                  `json:"recipientAddress,omitempty"`
	TargetChain       string                  `json:"targetChain,omitempty"`
	IsNewAddress      bool                    `json:"isNewAddress,omitempty"`
	FeeLabel          string                  `json:"feeLabel,omitempty"`
	ArrivalLabel      string                  `json:"arrivalLabel,omitempty"`
	RelayRequestID    string                  `json:"relayRequestId,omitempty"`
	LookupTables      []string                `json:"lookupTables,omitempty"`
	InnerInstructions []SerializedInstruction `json:"innerInstructions,omitempty"`
	VaultSource       string                  `json:"vaultSource,omitempty"`
}

type ApprovalIntent struct {
	ID                  string                   `json:"id"`
	GrantID             string                   `json:"grantId"`
	WalletAddress       string                   `json:"walletAddress"`
	SettingsPDA         string                   `json:"settingsPda"`
	Assistant           string                   `json:"assistant"`
	AgentName           string                   `json:"agentName"`
	IdempotencyKey      string                   `json:"idempotencyKey"`
	QuoteID             *string                  `json:"quoteId,omitempty"`
	Kind                string                   `json:"kind"`   // withdraw | bridge | swap | custom_tx
	Status              string                   `json:"status"` // awaiting_user_approval | approved | rejected | expired | submitted | completed | failed
	ActionTitle         string                   `json:"actionTitle"`
	AISummaryNote       string                   `json:"aiSummaryNote"`
	Metadata            IntentMetadata           `json:"metadata"`
	WrappedTxBase64     string                   `json:"wrappedTxBase64"`
	SimDiff             []txguard.BalanceDelta   `json:"simDiff"`
	LatestSimDiff       []txguard.BalanceDelta   `json:"latestSimDiff,omitempty"`
	SimulationDrifted   bool                     `json:"simulationDrifted"`
	VerifiedPrograms    []txguard.ProgramVerdict `json:"verifiedPrograms"`
	AllProgramsVerified bool                     `json:"allProgramsVerified"`
	DeliveryChannels    []string                 `json:"deliveryChannels"`
	TxSignature         *string                  `json:"txSignature,omitempty"`
	FailureReason       *string                  `json:"failureReason,omitempty"`
	ExpiresAt           time.Time                `json:"expiresAt"`
	DecidedAt           *time.Time               `json:"decidedAt,omitempty"`
	CreatedAt           time.Time                `json:"createdAt"`
	UpdatedAt           time.Time                `json:"updatedAt"`
}

// ---------- MemoryStore quote & approval intent methods ----------

func (m *MemoryStore) CreateQuote(_ context.Context, q AgentQuote) (AgentQuote, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.quotes == nil {
		m.quotes = map[string]AgentQuote{}
	}
	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}
	m.quotes[q.ID] = q
	return q, nil
}

func (m *MemoryStore) ConsumeQuote(_ context.Context, grantID, quoteID string, now time.Time) (AgentQuote, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	q, ok := m.quotes[quoteID]
	if !ok || q.GrantID != grantID {
		return AgentQuote{}, ErrNotFound
	}
	if q.ConsumedAt != nil {
		return AgentQuote{}, ErrAlreadyConsumed
	}
	if !now.Before(q.ExpiresAt) {
		return AgentQuote{}, ErrExpired
	}
	t := now.UTC()
	q.ConsumedAt = &t
	m.quotes[quoteID] = q
	return q, nil
}

func (m *MemoryStore) CreateOrGetApprovalIntent(_ context.Context, intent ApprovalIntent) (ApprovalIntent, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.intents == nil {
		m.intents = map[string]ApprovalIntent{}
	}
	for _, existing := range m.intents {
		if existing.GrantID == intent.GrantID && existing.IdempotencyKey == intent.IdempotencyKey {
			return existing, false, nil
		}
	}
	if intent.ID == "" {
		intent.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if intent.CreatedAt.IsZero() {
		intent.CreatedAt = now
	}
	if intent.UpdatedAt.IsZero() {
		intent.UpdatedAt = now
	}
	if intent.Status == "" {
		intent.Status = "awaiting_user_approval"
	}
	m.intents[intent.ID] = intent
	return intent, true, nil
}

func (m *MemoryStore) GetApprovalIntent(_ context.Context, id string) (ApprovalIntent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	intent, ok := m.intents[id]
	if !ok {
		return ApprovalIntent{}, ErrNotFound
	}
	return intent, nil
}

func (m *MemoryStore) ListApprovalIntentsByWallet(_ context.Context, wallet string, statusFilter string, limit int) ([]ApprovalIntent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var out []ApprovalIntent
	for _, intent := range m.intents {
		if intent.WalletAddress != wallet {
			continue
		}
		if statusFilter != "" && intent.Status != statusFilter {
			continue
		}
		out = append(out, intent)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) UpdateApprovalIntentSimulation(_ context.Context, id string, latest []txguard.BalanceDelta, drifted bool, wrappedTxBase64 string, now time.Time) (ApprovalIntent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	intent, ok := m.intents[id]
	if !ok {
		return ApprovalIntent{}, ErrNotFound
	}
	intent.LatestSimDiff = latest
	intent.SimulationDrifted = drifted
	if wrappedTxBase64 != "" {
		intent.WrappedTxBase64 = wrappedTxBase64
	}
	intent.UpdatedAt = now.UTC()
	m.intents[id] = intent
	return intent, nil
}

func (m *MemoryStore) UpdateApprovalIntentStatus(_ context.Context, wallet, id, status string, txSig, failureReason *string, now time.Time) (ApprovalIntent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	intent, ok := m.intents[id]
	if !ok || (wallet != "" && intent.WalletAddress != wallet) {
		return ApprovalIntent{}, ErrNotFound
	}
	intent.Status = status
	if txSig != nil {
		v := *txSig
		intent.TxSignature = &v
	}
	if failureReason != nil {
		v := *failureReason
		intent.FailureReason = &v
	}
	t := now.UTC()
	if intent.DecidedAt == nil && status != "awaiting_user_approval" {
		intent.DecidedAt = &t
	}
	intent.UpdatedAt = t
	m.intents[id] = intent
	return intent, nil
}

func (m *MemoryStore) UpdateApprovalIntentChannels(_ context.Context, id string, channels []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	intent, ok := m.intents[id]
	if !ok {
		return ErrNotFound
	}
	intent.DeliveryChannels = channels
	m.intents[id] = intent
	return nil
}

// ---------- PGStore quote & approval intent methods ----------

func (p *PGStore) CreateQuote(ctx context.Context, q AgentQuote) (AgentQuote, error) {
	if q.ID == "" {
		q.ID = uuid.NewString()
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}
	raw := q.QuoteJSON
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	err := p.pool.QueryRow(ctx, `
		INSERT INTO agent_quotes (id, grant_id, wallet_address, settings_pda, kind, quote_json, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id::text, created_at
	`, q.ID, q.GrantID, q.WalletAddress, q.SettingsPDA, q.Kind, raw, q.ExpiresAt, q.CreatedAt).
		Scan(&q.ID, &q.CreatedAt)
	return q, err
}

func (p *PGStore) ConsumeQuote(ctx context.Context, grantID, quoteID string, now time.Time) (AgentQuote, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return AgentQuote{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var q AgentQuote
	err = tx.QueryRow(ctx, `
		SELECT id::text, grant_id::text, wallet_address, settings_pda, kind, quote_json, expires_at, consumed_at, created_at
		FROM agent_quotes
		WHERE id = $1 AND grant_id = $2
		FOR UPDATE
	`, quoteID, grantID).Scan(
		&q.ID, &q.GrantID, &q.WalletAddress, &q.SettingsPDA, &q.Kind, &q.QuoteJSON, &q.ExpiresAt, &q.ConsumedAt, &q.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentQuote{}, ErrNotFound
	}
	if err != nil {
		return AgentQuote{}, err
	}
	if q.ConsumedAt != nil {
		return AgentQuote{}, ErrAlreadyConsumed
	}
	if !now.Before(q.ExpiresAt) {
		return AgentQuote{}, ErrExpired
	}
	t := now.UTC()
	if _, err := tx.Exec(ctx, `UPDATE agent_quotes SET consumed_at = $2 WHERE id = $1`, q.ID, t); err != nil {
		return AgentQuote{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return AgentQuote{}, err
	}
	q.ConsumedAt = &t
	return q, nil
}

func scanApprovalIntent(row pgx.Row) (ApprovalIntent, error) {
	var (
		out      ApprovalIntent
		metaRaw  []byte
		diffRaw  []byte
		latRaw   []byte
		progRaw  []byte
		chanRaw  []byte
	)
	err := row.Scan(
		&out.ID, &out.GrantID, &out.WalletAddress, &out.SettingsPDA,
		&out.Assistant, &out.AgentName, &out.IdempotencyKey, &out.QuoteID,
		&out.Kind, &out.Status, &out.ActionTitle, &out.AISummaryNote,
		&metaRaw, &out.WrappedTxBase64, &diffRaw, &latRaw,
		&out.SimulationDrifted, &progRaw, &out.AllProgramsVerified,
		&chanRaw, &out.TxSignature, &out.FailureReason,
		&out.ExpiresAt, &out.DecidedAt, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApprovalIntent{}, ErrNotFound
	}
	if err != nil {
		return ApprovalIntent{}, err
	}
	_ = json.Unmarshal(metaRaw, &out.Metadata)
	_ = json.Unmarshal(diffRaw, &out.SimDiff)
	if len(latRaw) > 0 {
		_ = json.Unmarshal(latRaw, &out.LatestSimDiff)
	}
	_ = json.Unmarshal(progRaw, &out.VerifiedPrograms)
	_ = json.Unmarshal(chanRaw, &out.DeliveryChannels)
	if out.SimDiff == nil {
		out.SimDiff = []txguard.BalanceDelta{}
	}
	if out.VerifiedPrograms == nil {
		out.VerifiedPrograms = []txguard.ProgramVerdict{}
	}
	if out.DeliveryChannels == nil {
		out.DeliveryChannels = []string{}
	}
	return out, nil
}

const approvalIntentSelectCols = `
	id::text, grant_id::text, wallet_address, settings_pda,
	assistant, agent_name, idempotency_key, quote_id::text,
	kind, status, action_title, ai_summary_note,
	metadata_json, wrapped_tx_base64, sim_diff_json, latest_sim_diff_json,
	simulation_drifted, verified_programs_json, all_programs_verified,
	delivery_channels_json, tx_signature, failure_reason,
	expires_at, decided_at, created_at, updated_at
`

func (p *PGStore) CreateOrGetApprovalIntent(ctx context.Context, intent ApprovalIntent) (ApprovalIntent, bool, error) {
	if intent.ID == "" {
		intent.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if intent.CreatedAt.IsZero() {
		intent.CreatedAt = now
	}
	if intent.UpdatedAt.IsZero() {
		intent.UpdatedAt = now
	}
	if intent.Status == "" {
		intent.Status = "awaiting_user_approval"
	}
	metaRaw, _ := json.Marshal(intent.Metadata)
	diffRaw, _ := json.Marshal(intent.SimDiff)
	progRaw, _ := json.Marshal(intent.VerifiedPrograms)
	chanRaw, _ := json.Marshal(intent.DeliveryChannels)

	inserted, err := scanApprovalIntent(p.pool.QueryRow(ctx, `
		INSERT INTO agent_approval_intents (
			id, grant_id, wallet_address, settings_pda,
			assistant, agent_name, idempotency_key, quote_id,
			kind, status, action_title, ai_summary_note,
			metadata_json, wrapped_tx_base64, sim_diff_json,
			simulation_drifted, verified_programs_json, all_programs_verified,
			delivery_channels_json, expires_at, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4,
			$5, $6, $7, $8,
			$9, $10, $11, $12,
			$13, $14, $15,
			$16, $17, $18,
			$19, $20, $21, $22
		)
		ON CONFLICT (grant_id, idempotency_key) DO NOTHING
		RETURNING `+approvalIntentSelectCols,
		intent.ID, intent.GrantID, intent.WalletAddress, intent.SettingsPDA,
		intent.Assistant, intent.AgentName, intent.IdempotencyKey, intent.QuoteID,
		intent.Kind, intent.Status, intent.ActionTitle, intent.AISummaryNote,
		metaRaw, intent.WrappedTxBase64, diffRaw,
		intent.SimulationDrifted, progRaw, intent.AllProgramsVerified,
		chanRaw, intent.ExpiresAt, intent.CreatedAt, intent.UpdatedAt,
	))
	if err == nil {
		return inserted, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return ApprovalIntent{}, false, err
	}
	existing, err := scanApprovalIntent(p.pool.QueryRow(ctx, `
		SELECT `+approvalIntentSelectCols+`
		FROM agent_approval_intents
		WHERE grant_id = $1 AND idempotency_key = $2
	`, intent.GrantID, intent.IdempotencyKey))
	return existing, false, err
}

func (p *PGStore) GetApprovalIntent(ctx context.Context, id string) (ApprovalIntent, error) {
	var out ApprovalIntent
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var sErr error
		out, sErr = scanApprovalIntent(tx.QueryRow(ctx, `
			SELECT `+approvalIntentSelectCols+`
			FROM agent_approval_intents
			WHERE id = $1
		`, id))
		return sErr
	})
	return out, err
}

func (p *PGStore) ListApprovalIntentsByWallet(ctx context.Context, wallet string, statusFilter string, limit int) ([]ApprovalIntent, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var out []ApprovalIntent
	err := p.withReadTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var (
			rows pgx.Rows
			qErr error
		)
		if statusFilter != "" {
			rows, qErr = tx.Query(ctx, `
				SELECT `+approvalIntentSelectCols+`
				FROM agent_approval_intents
				WHERE wallet_address = $1 AND status = $2
				ORDER BY created_at DESC
				LIMIT $3
			`, wallet, statusFilter, limit)
		} else {
			rows, qErr = tx.Query(ctx, `
				SELECT `+approvalIntentSelectCols+`
				FROM agent_approval_intents
				WHERE wallet_address = $1
				ORDER BY created_at DESC
				LIMIT $2
			`, wallet, limit)
		}
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			item, sErr := scanApprovalIntent(rows)
			if sErr != nil {
				return sErr
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) UpdateApprovalIntentSimulation(ctx context.Context, id string, latest []txguard.BalanceDelta, drifted bool, wrappedTxBase64 string, now time.Time) (ApprovalIntent, error) {
	latRaw, _ := json.Marshal(latest)
	return scanApprovalIntent(p.pool.QueryRow(ctx, `
		UPDATE agent_approval_intents
		SET latest_sim_diff_json = $2,
		    simulation_drifted = $3,
		    wrapped_tx_base64 = CASE WHEN $4 <> '' THEN $4 ELSE wrapped_tx_base64 END,
		    updated_at = $5
		WHERE id = $1
		RETURNING `+approvalIntentSelectCols,
		id, latRaw, drifted, wrappedTxBase64, now.UTC(),
	))
}

func (p *PGStore) UpdateApprovalIntentStatus(ctx context.Context, wallet, id, status string, txSig, failureReason *string, now time.Time) (ApprovalIntent, error) {
	return scanApprovalIntent(p.pool.QueryRow(ctx, `
		UPDATE agent_approval_intents
		SET status = $3,
		    tx_signature = COALESCE($4, tx_signature),
		    failure_reason = COALESCE($5, failure_reason),
		    decided_at = COALESCE(decided_at, CASE WHEN $3 <> 'awaiting_user_approval' THEN $6 ELSE NULL END),
		    updated_at = $6
		WHERE id = $1 AND ($2 = '' OR wallet_address = $2)
		RETURNING `+approvalIntentSelectCols,
		id, wallet, status, txSig, failureReason, now.UTC(),
	))
}

func (p *PGStore) UpdateApprovalIntentChannels(ctx context.Context, id string, channels []string) error {
	raw, _ := json.Marshal(channels)
	_, err := p.pool.Exec(ctx, `UPDATE agent_approval_intents SET delivery_channels_json = $2 WHERE id = $1`, id, raw)
	return err
}
