package agentmcp

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
)

type Store interface {
	UpsertOAuthClient(ctx context.Context, client OAuthClient) error
	GetOAuthClient(ctx context.Context, clientID string) (OAuthClient, error)

	CreateGrant(ctx context.Context, grant Grant) (Grant, error)
	GetGrant(ctx context.Context, id string) (Grant, error)
	ListGrantsByWallet(ctx context.Context, wallet string) ([]Grant, error)
	TouchGrant(ctx context.Context, id string, usedAt time.Time) error
	SetGrantStatus(ctx context.Context, wallet, id, status string, now time.Time) (Grant, error)
	SetAllGrantsStatus(ctx context.Context, wallet, fromStatus, toStatus string, now time.Time) (int, error)
	UpdateGrantGuardrails(ctx context.Context, wallet, id string, guardrails Guardrails, now time.Time) (Grant, error)

	CreateAuthCode(ctx context.Context, code AuthCode) error
	ConsumeAuthCode(ctx context.Context, codeHash string, now time.Time) (AuthCode, error)

	CreateRefreshToken(ctx context.Context, tok RefreshToken) error
	RotateRefreshToken(ctx context.Context, oldHash string, next RefreshToken, now time.Time) (RefreshToken, error)
	RevokeRefreshTokenByHash(ctx context.Context, tokenHash string, now time.Time) (string, error)

	CreateAPIKey(ctx context.Context, key APIKey) (APIKey, error)
	LookupAPIKeyByHash(ctx context.Context, keyHash string) (APIKey, Grant, error)
	TouchAPIKey(ctx context.Context, keyID string, usedAt time.Time) error
	RevokeAPIKeysByGrant(ctx context.Context, grantID string, now time.Time) error

	CreatePairingSession(ctx context.Context, session PairingSession) (PairingSession, error)
	GetPairingByDeviceHash(ctx context.Context, deviceHash string) (PairingSession, error)
	GetPairingByUserCode(ctx context.Context, userCode string) (PairingSession, error)
	TouchPairingPoll(ctx context.Context, id string, polledAt time.Time) error
	ApprovePairingSession(ctx context.Context, userCode, wallet, grantID string) (PairingSession, error)
	DenyPairingSession(ctx context.Context, userCode, wallet string) (PairingSession, error)
	ConsumePairingSession(ctx context.Context, deviceHash string, now time.Time) (PairingSession, error)

	AppendAuditEvent(ctx context.Context, ev AuditEvent) error
	ListAuditEventsByWallet(ctx context.Context, wallet string, limit int) ([]AuditEvent, error)

	CreateQuote(ctx context.Context, q AgentQuote) (AgentQuote, error)
	ConsumeQuote(ctx context.Context, grantID, quoteID string, now time.Time) (AgentQuote, error)

	CreateOrGetApprovalIntent(ctx context.Context, intent ApprovalIntent) (ApprovalIntent, bool, error)
	GetApprovalIntent(ctx context.Context, id string) (ApprovalIntent, error)
	ListApprovalIntentsByWallet(ctx context.Context, wallet string, statusFilter string, limit int) ([]ApprovalIntent, error)
	UpdateApprovalIntentSimulation(ctx context.Context, id string, latest []txguard.BalanceDelta, drifted bool, wrappedTxBase64 string, now time.Time) (ApprovalIntent, error)
	UpdateApprovalIntentStatus(ctx context.Context, wallet, id, status string, txSig, failureReason *string, now time.Time) (ApprovalIntent, error)
	UpdateApprovalIntentChannels(ctx context.Context, id string, channels []string) error

	UpsertSquadsPolicy(ctx context.Context, rec SquadsPolicyRecord) (SquadsPolicyRecord, error)
	ListSquadsPoliciesByWallet(ctx context.Context, wallet string) ([]SquadsPolicyRecord, error)
	UpdateSquadsPolicyStatus(ctx context.Context, wallet, policyPDA, status string, txSig *string, now time.Time) (SquadsPolicyRecord, error)

	CreateOrGetInternalMove(ctx context.Context, move InternalMoveRecord) (InternalMoveRecord, bool, error)
	GetInternalMove(ctx context.Context, id string) (InternalMoveRecord, error)
	ListRecentInternalMovesByWallet(ctx context.Context, wallet string, since time.Time) ([]InternalMoveRecord, error)
	UpdateInternalMoveStatus(ctx context.Context, id, status string, txSig, handoffSig, refusalCode *string, now time.Time) (InternalMoveRecord, error)

	CreateVaultExitReservation(ctx context.Context, res VaultExitReservation) (VaultExitReservation, error)
	HasActiveVaultExitReservation(ctx context.Context, vault1Address string, now time.Time) (bool, error)
	UpdateVaultExitReservationStatus(ctx context.Context, id, status string, now time.Time) error

	UpsertTrustedDestination(ctx context.Context, rec TrustedDestinationRecord) (TrustedDestinationRecord, error)
	ListTrustedDestinationsByWallet(ctx context.Context, wallet string) ([]TrustedDestinationRecord, error)
	RemoveTrustedDestination(ctx context.Context, wallet, id string, now time.Time) (TrustedDestinationRecord, error)

	ReserveSpendingBudget(ctx context.Context, req SpendingReservationRecord, dailyCapRaw uint64, now time.Time) (SpendingReservationRecord, bool, error)
	GetSpendingReservation(ctx context.Context, id string) (SpendingReservationRecord, error)
	GetSpendingReservationByIdempotency(ctx context.Context, grantID, idempotencyKey string) (SpendingReservationRecord, error)
	UpdateSpendingReservationStatus(ctx context.Context, id, status string, txSig *string, now time.Time) (SpendingReservationRecord, error)
	SumActiveSpendingUsage24h(ctx context.Context, wallet, policyPDA string, now time.Time) (uint64, error)
}

// MemoryStore is an in-memory Store implementation used by unit and
// integration tests without requiring a live Postgres database.
type MemoryStore struct {
	mu          sync.Mutex
	clients     map[string]OAuthClient
	grants      map[string]Grant
	codes       map[string]AuthCode
	refresh     map[string]RefreshToken
	apiKeys     map[string]APIKey // keyed by keyHashSHA256
	pairings    map[string]PairingSession
	audits      []AuditEvent
	quotes      map[string]AgentQuote
	intents     map[string]ApprovalIntent
	policies    map[string]SquadsPolicyRecord
	moves       map[string]InternalMoveRecord
	exitRes     map[string]VaultExitReservation
	trustedDest map[string]TrustedDestinationRecord
	spendRes    map[string]SpendingReservationRecord
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		clients:     map[string]OAuthClient{},
		grants:      map[string]Grant{},
		codes:       map[string]AuthCode{},
		refresh:     map[string]RefreshToken{},
		apiKeys:     map[string]APIKey{},
		pairings:    map[string]PairingSession{},
		quotes:      map[string]AgentQuote{},
		intents:     map[string]ApprovalIntent{},
		policies:    map[string]SquadsPolicyRecord{},
		moves:       map[string]InternalMoveRecord{},
		exitRes:     map[string]VaultExitReservation{},
		trustedDest: map[string]TrustedDestinationRecord{},
		spendRes:    map[string]SpendingReservationRecord{},
	}
}

func (m *MemoryStore) UpsertOAuthClient(_ context.Context, client OAuthClient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if client.CreatedAt.IsZero() {
		client.CreatedAt = time.Now().UTC()
	}
	client.UpdatedAt = time.Now().UTC()
	m.clients[client.ClientID] = client
	return nil
}

func (m *MemoryStore) GetOAuthClient(_ context.Context, clientID string) (OAuthClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.clients[clientID]
	if !ok {
		return OAuthClient{}, ErrNotFound
	}
	return c, nil
}

func (m *MemoryStore) CreateGrant(_ context.Context, grant Grant) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if grant.ID == "" {
		grant.ID = uuid.NewString()
	}
	if grant.CreatedAt.IsZero() {
		grant.CreatedAt = time.Now().UTC()
	}
	if grant.UpdatedAt.IsZero() {
		grant.UpdatedAt = grant.CreatedAt
	}
	if grant.LastUsedAt.IsZero() {
		grant.LastUsedAt = grant.CreatedAt
	}
	if grant.Status == "" {
		grant.Status = "active"
	}
	m.grants[grant.ID] = grant
	return grant, nil
}

func (m *MemoryStore) GetGrant(_ context.Context, id string) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return Grant{}, ErrNotFound
	}
	return g, nil
}

func (m *MemoryStore) ListGrantsByWallet(_ context.Context, wallet string) ([]Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Grant, 0)
	for _, g := range m.grants {
		if g.WalletAddress == wallet && g.Status != "revoked" {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *MemoryStore) TouchGrant(_ context.Context, id string, usedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return ErrNotFound
	}
	g.LastUsedAt = usedAt
	g.UpdatedAt = usedAt
	m.grants[id] = g
	return nil
}

func (m *MemoryStore) SetGrantStatus(_ context.Context, wallet, id, status string, now time.Time) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok || (wallet != "" && g.WalletAddress != wallet) {
		return Grant{}, ErrNotFound
	}
	g.Status = status
	g.UpdatedAt = now
	if status == "revoked" {
		ts := now
		g.RevokedAt = &ts
		for h, tok := range m.refresh {
			if tok.GrantID == id && tok.RevokedAt == nil {
				tok.RevokedAt = &ts
				m.refresh[h] = tok
			}
		}
		for h, k := range m.apiKeys {
			if k.GrantID == id && k.RevokedAt == nil {
				k.RevokedAt = &ts
				m.apiKeys[h] = k
			}
		}
	}
	m.grants[id] = g
	return g, nil
}

func (m *MemoryStore) SetAllGrantsStatus(_ context.Context, wallet, fromStatus, toStatus string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for id, g := range m.grants {
		if g.WalletAddress == wallet && g.Status == fromStatus {
			g.Status = toStatus
			g.UpdatedAt = now
			m.grants[id] = g
			count++
		}
	}
	return count, nil
}

func (m *MemoryStore) UpdateGrantGuardrails(_ context.Context, wallet, id string, guardrails Guardrails, now time.Time) (Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok || g.WalletAddress != wallet {
		return Grant{}, ErrNotFound
	}
	g.Guardrails = guardrails
	g.UpdatedAt = now
	m.grants[id] = g
	return g, nil
}

func (m *MemoryStore) CreateAuthCode(_ context.Context, code AuthCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.codes[code.CodeHashSHA256] = code
	return nil
}

func (m *MemoryStore) ConsumeAuthCode(_ context.Context, codeHash string, now time.Time) (AuthCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.codes[codeHash]
	if !ok {
		return AuthCode{}, ErrNotFound
	}
	if c.ConsumedAt != nil {
		return AuthCode{}, ErrAlreadyConsumed
	}
	if !now.Before(c.ExpiresAt) {
		return AuthCode{}, ErrExpired
	}
	ts := now
	c.ConsumedAt = &ts
	m.codes[codeHash] = c
	return c, nil
}

func (m *MemoryStore) CreateRefreshToken(_ context.Context, tok RefreshToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refresh[tok.TokenHashSHA256] = tok
	return nil
}

func (m *MemoryStore) RotateRefreshToken(_ context.Context, oldHash string, next RefreshToken, now time.Time) (RefreshToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.refresh[oldHash]
	if !ok {
		return RefreshToken{}, ErrNotFound
	}
	if cur.RotatedAt != nil {
		// Refresh token replay! Revoke entire token family and grant.
		ts := now
		for h, tok := range m.refresh {
			if tok.FamilyID == cur.FamilyID && tok.RevokedAt == nil {
				tok.RevokedAt = &ts
				m.refresh[h] = tok
			}
		}
		if g, exists := m.grants[cur.GrantID]; exists {
			g.Status = "revoked"
			g.RevokedAt = &ts
			g.UpdatedAt = now
			m.grants[cur.GrantID] = g
		}
		return RefreshToken{}, ErrRefreshTokenReplay
	}
	if cur.RevokedAt != nil {
		return RefreshToken{}, ErrGrantInactive
	}
	if !now.Before(cur.ExpiresAt) {
		return RefreshToken{}, ErrExpired
	}
	if next.GrantID == "" {
		next.GrantID = cur.GrantID
	}
	if next.FamilyID == "" {
		next.FamilyID = cur.FamilyID
	}
	if next.Resource == "" {
		next.Resource = cur.Resource
	}
	if g, exists := m.grants[cur.GrantID]; exists && g.ExpiresAt.Before(next.ExpiresAt) {
		next.ExpiresAt = g.ExpiresAt
	}
	ts := now
	cur.RotatedAt = &ts
	m.refresh[oldHash] = cur
	m.refresh[next.TokenHashSHA256] = next
	return cur, nil
}

func (m *MemoryStore) RevokeRefreshTokenByHash(_ context.Context, tokenHash string, now time.Time) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.refresh[tokenHash]
	if !ok {
		return "", ErrNotFound
	}
	ts := now
	for h, tok := range m.refresh {
		if tok.GrantID == cur.GrantID && tok.RevokedAt == nil {
			tok.RevokedAt = &ts
			m.refresh[h] = tok
		}
	}
	if g, exists := m.grants[cur.GrantID]; exists {
		g.Status = "revoked"
		g.RevokedAt = &ts
		g.UpdatedAt = now
		m.grants[cur.GrantID] = g
	}
	return cur.GrantID, nil
}

func (m *MemoryStore) CreateAPIKey(_ context.Context, key APIKey) (APIKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key.ID == "" {
		key.ID = uuid.NewString()
	}
	m.apiKeys[key.KeyHashSHA256] = key
	return key, nil
}

func (m *MemoryStore) LookupAPIKeyByHash(_ context.Context, keyHash string) (APIKey, Grant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.apiKeys[keyHash]
	if !ok {
		return APIKey{}, Grant{}, ErrNotFound
	}
	g, ok := m.grants[k.GrantID]
	if !ok {
		return APIKey{}, Grant{}, ErrNotFound
	}
	return k, g, nil
}

func (m *MemoryStore) TouchAPIKey(_ context.Context, keyID string, usedAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for h, k := range m.apiKeys {
		if k.ID == keyID {
			k.LastUsedAt = usedAt
			m.apiKeys[h] = k
			return nil
		}
	}
	return ErrNotFound
}

func (m *MemoryStore) RevokeAPIKeysByGrant(_ context.Context, grantID string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ts := now
	for h, k := range m.apiKeys {
		if k.GrantID == grantID && k.RevokedAt == nil {
			k.RevokedAt = &ts
			m.apiKeys[h] = k
		}
	}
	return nil
}

func (m *MemoryStore) CreatePairingSession(_ context.Context, session PairingSession) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session.ID == "" {
		session.ID = uuid.NewString()
	}
	m.pairings[session.ID] = session
	return session, nil
}

func (m *MemoryStore) GetPairingByDeviceHash(_ context.Context, deviceHash string) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.pairings {
		if p.DeviceCodeHashSHA256 == deviceHash {
			return p, nil
		}
	}
	return PairingSession{}, ErrNotFound
}

func (m *MemoryStore) GetPairingByUserCode(_ context.Context, userCode string) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm := NormalizeUserCode(userCode)
	for _, p := range m.pairings {
		if p.UserCode == norm {
			return p, nil
		}
	}
	return PairingSession{}, ErrNotFound
}

func (m *MemoryStore) TouchPairingPoll(_ context.Context, id string, polledAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pairings[id]
	if !ok {
		return ErrNotFound
	}
	ts := polledAt
	p.LastPolledAt = &ts
	m.pairings[id] = p
	return nil
}

func (m *MemoryStore) ApprovePairingSession(_ context.Context, userCode, wallet, grantID string) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm := NormalizeUserCode(userCode)
	for id, p := range m.pairings {
		if p.UserCode == norm {
			if p.Status != "pending" {
				return PairingSession{}, ErrAlreadyConsumed
			}
			p.Status = "approved"
			gID := grantID
			w := wallet
			p.GrantID = &gID
			p.ApprovedByWallet = &w
			m.pairings[id] = p
			return p, nil
		}
	}
	return PairingSession{}, ErrNotFound
}

func (m *MemoryStore) DenyPairingSession(_ context.Context, userCode, wallet string) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	norm := NormalizeUserCode(userCode)
	for id, p := range m.pairings {
		if p.UserCode == norm {
			if p.Status != "pending" {
				return PairingSession{}, ErrAlreadyConsumed
			}
			p.Status = "denied"
			w := wallet
			p.ApprovedByWallet = &w
			m.pairings[id] = p
			return p, nil
		}
	}
	return PairingSession{}, ErrNotFound
}

func (m *MemoryStore) ConsumePairingSession(_ context.Context, deviceHash string, now time.Time) (PairingSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, p := range m.pairings {
		if p.DeviceCodeHashSHA256 == deviceHash {
			if !now.Before(p.ExpiresAt) {
				p.Status = "expired"
				m.pairings[id] = p
				return PairingSession{}, ErrExpired
			}
			if p.Status != "approved" {
				return PairingSession{}, ErrAlreadyConsumed
			}
			p.Status = "consumed"
			m.pairings[id] = p
			return p, nil
		}
	}
	return PairingSession{}, ErrNotFound
}

func (m *MemoryStore) AppendAuditEvent(_ context.Context, ev AuditEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ev.ID == "" {
		ev.ID = uuid.NewString()
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	m.audits = append(m.audits, ev)
	return nil
}

func (m *MemoryStore) ListAuditEventsByWallet(_ context.Context, wallet string, limit int) ([]AuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out := make([]AuditEvent, 0, limit)
	for i := len(m.audits) - 1; i >= 0 && len(out) < limit; i-- {
		if m.audits[i].WalletAddress == wallet {
			out = append(out, m.audits[i])
		}
	}
	return out, nil
}
