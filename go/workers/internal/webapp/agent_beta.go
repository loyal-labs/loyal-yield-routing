package webapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
)

const (
	agentBetaStatusPath   = "/api/agent/beta/status"
	agentBetaRedeemPath   = "/api/agent/beta/redeem"
	agentBetaWaitlistPath = "/api/agent/beta/waitlist"
)

type AgentBetaGateMode string

const (
	AgentBetaInviteOnly AgentBetaGateMode = "invite_only"
	AgentBetaOpen       AgentBetaGateMode = "open"
)

func ParseAgentBetaGateMode(raw string) (AgentBetaGateMode, error) {
	switch mode := AgentBetaGateMode(strings.ToLower(strings.TrimSpace(raw))); mode {
	case "", AgentBetaInviteOnly:
		return AgentBetaInviteOnly, nil
	case AgentBetaOpen:
		return AgentBetaOpen, nil
	default:
		return "", errors.New("AGENT_BETA_GATE_MODE: want invite_only or open")
	}
}

var (
	agentBetaCodePattern       = regexp.MustCompile(`^[A-Z0-9]{6}$`)
	agentBetaAllowedAssistants = map[string]bool{
		"chatgpt": true,
		"claude":  true,
		"grok":    true,
		"dot":     true,
		"other":   true,
	}
)

// NormalizeAgentBetaCode validates and hashes a 6-character invite code.
// Plaintext codes are never returned in logs or stored in the database.
func NormalizeAgentBetaCode(raw string) (code, hashHex string, ok bool) {
	normalized := strings.ToUpper(strings.TrimSpace(raw))
	if !agentBetaCodePattern.MatchString(normalized) {
		return "", "", false
	}
	sum := sha256.Sum256([]byte(normalized))
	return normalized, hex.EncodeToString(sum[:]), true
}

func normalizePreferredAssistant(raw *string) (*string, bool) {
	if raw == nil {
		return nil, true
	}
	trimmed := strings.ToLower(strings.TrimSpace(*raw))
	if trimmed == "" {
		return nil, true
	}
	if !agentBetaAllowedAssistants[trimmed] {
		return nil, false
	}
	return &trimmed, true
}

type AgentBetaRedeemOutcome uint8

const (
	AgentBetaRedeemAdmitted AgentBetaRedeemOutcome = iota
	AgentBetaRedeemAlreadyAdmitted
	AgentBetaRedeemRevoked
	AgentBetaRedeemInvalid
	AgentBetaRedeemDisabled
	AgentBetaRedeemExpired
	AgentBetaRedeemExhausted
)

type AgentBetaRecord struct {
	Admitted           bool
	Waitlisted         bool
	HasEmail           bool
	PreferredAssistant *string
}

type AgentBetaWaitlistJoinResult struct {
	Record       AgentBetaRecord
	WaitlistID   string
	Email        string
	ShouldNotify bool
}

type AgentBetaStore interface {
	Status(ctx context.Context, wallet string) (AgentBetaRecord, error)
	Redeem(ctx context.Context, p Principal, codeHash string) (AgentBetaRedeemOutcome, error)
	JoinWaitlist(ctx context.Context, p Principal, preferredAssistant, suppliedEmail *string) (AgentBetaWaitlistJoinResult, error)
}

type pgAgentBetaStore struct {
	pool *pgxpool.Pool
}

func NewAgentBetaStore(pool *pgxpool.Pool) AgentBetaStore {
	if pool == nil {
		return nil
	}
	return &pgAgentBetaStore{pool: pool}
}

func (s *pgAgentBetaStore) Status(ctx context.Context, wallet string) (AgentBetaRecord, error) {
	var rec AgentBetaRecord
	err := readContent(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS (
				SELECT 1 FROM agent_beta_access
				WHERE wallet_address = $1 AND revoked_at IS NULL
			)`, wallet,
		).Scan(&rec.Admitted); err != nil {
			return err
		}
		var (
			assistant     *string
			waitlistEmail *string
		)
		err := tx.QueryRow(ctx,
			`SELECT preferred_assistant, email FROM agent_beta_waitlist WHERE wallet_address = $1`,
			wallet,
		).Scan(&assistant, &waitlistEmail)
		if err == nil {
			rec.Waitlisted = true
			rec.PreferredAssistant = assistant
			if waitlistEmail != nil && strings.TrimSpace(*waitlistEmail) != "" {
				rec.HasEmail = true
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !rec.HasEmail {
			var hasAppEmail bool
			if err := tx.QueryRow(ctx,
				`SELECT EXISTS (
					SELECT 1 FROM app_users
					WHERE provider = 'solana' AND subject_address = $1
					  AND email IS NOT NULL AND length(btrim(email)) > 0
				)`, wallet,
			).Scan(&hasAppEmail); err != nil {
				return err
			}
			rec.HasEmail = hasAppEmail
		}
		return nil
	})
	return rec, err
}

func (s *pgAgentBetaStore) Redeem(ctx context.Context, p Principal, codeHash string) (AgentBetaRedeemOutcome, error) {
	txCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(txCtx)
	if err != nil {
		return AgentBetaRedeemInvalid, err
	}
	defer tx.Rollback(txCtx) //nolint:errcheck

	wallet := p.Wallet.String()
	settings := p.Settings.String()

	var revokedAt *time.Time
	err = tx.QueryRow(txCtx,
		`SELECT revoked_at FROM agent_beta_access WHERE wallet_address = $1 FOR UPDATE`,
		wallet,
	).Scan(&revokedAt)
	switch {
	case err == nil:
		if revokedAt != nil {
			return AgentBetaRedeemRevoked, nil
		}
		return AgentBetaRedeemAlreadyAdmitted, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return AgentBetaRedeemInvalid, err
	}

	var (
		inviteID   string
		maxUses    int
		useCount   int
		expiresAt  *time.Time
		disabledAt *time.Time
	)
	err = tx.QueryRow(txCtx,
		`SELECT id::text, max_uses, use_count, expires_at, disabled_at
		 FROM agent_beta_invites
		 WHERE code_hash_sha256 = $1
		 FOR UPDATE`,
		codeHash,
	).Scan(&inviteID, &maxUses, &useCount, &expiresAt, &disabledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AgentBetaRedeemInvalid, nil
	}
	if err != nil {
		return AgentBetaRedeemInvalid, err
	}
	if disabledAt != nil {
		return AgentBetaRedeemDisabled, nil
	}
	if expiresAt != nil && !expiresAt.After(time.Now().UTC()) {
		return AgentBetaRedeemExpired, nil
	}
	if useCount >= maxUses {
		return AgentBetaRedeemExhausted, nil
	}

	tag, err := tx.Exec(txCtx,
		`UPDATE agent_beta_invites
		 SET use_count = use_count + 1
		 WHERE id = $1::uuid AND use_count < max_uses`,
		inviteID,
	)
	if err != nil {
		return AgentBetaRedeemInvalid, err
	}
	if tag.RowsAffected() == 0 {
		return AgentBetaRedeemExhausted, nil
	}

	var userID *string
	var foundUserID string
	if err := tx.QueryRow(txCtx,
		`SELECT id::text FROM app_users WHERE provider = 'solana' AND subject_address = $1`,
		wallet,
	).Scan(&foundUserID); err == nil {
		userID = &foundUserID
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return AgentBetaRedeemInvalid, err
	}

	if _, err := tx.Exec(txCtx,
		`INSERT INTO agent_beta_access (user_id, wallet_address, settings_pda, invite_id)
		 VALUES ($1::uuid, $2, $3, $4::uuid)`,
		userID, wallet, settings, inviteID,
	); err != nil {
		return AgentBetaRedeemInvalid, err
	}
	if err := tx.Commit(txCtx); err != nil {
		return AgentBetaRedeemInvalid, err
	}
	return AgentBetaRedeemAdmitted, nil
}

func (s *pgAgentBetaStore) JoinWaitlist(ctx context.Context, p Principal, preferredAssistant, suppliedEmail *string) (AgentBetaWaitlistJoinResult, error) {
	txCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(txCtx)
	if err != nil {
		return AgentBetaWaitlistJoinResult{}, err
	}
	defer tx.Rollback(txCtx) //nolint:errcheck

	wallet := p.Wallet.String()
	var (
		userID   *string
		appEmail *string
		uid      string
	)
	if err := tx.QueryRow(txCtx,
		`SELECT id::text, email FROM app_users WHERE provider = 'solana' AND subject_address = $1`,
		wallet,
	).Scan(&uid, &appEmail); err == nil {
		userID = &uid
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return AgentBetaWaitlistJoinResult{}, err
	}

	var effectiveEmail *string
	if suppliedEmail != nil {
		v := *suppliedEmail
		effectiveEmail = &v
	} else if appEmail != nil {
		if norm, ok := email.NormalizeEmail(*appEmail); ok {
			effectiveEmail = &norm
		}
	}

	var prevEmail string
	var existingRaw *string
	if err := tx.QueryRow(txCtx,
		`SELECT email FROM agent_beta_waitlist WHERE wallet_address = $1 FOR UPDATE`,
		wallet,
	).Scan(&existingRaw); err == nil {
		if existingRaw != nil {
			if norm, ok := email.NormalizeEmail(*existingRaw); ok {
				prevEmail = norm
			}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return AgentBetaWaitlistJoinResult{}, err
	}

	var (
		waitlistID     string
		savedEmailRaw  *string
		savedAssistant *string
	)
	if err := tx.QueryRow(txCtx,
		`INSERT INTO agent_beta_waitlist (user_id, wallet_address, email, preferred_assistant)
		 VALUES ($1::uuid, $2, $3, $4)
		 ON CONFLICT (wallet_address) DO UPDATE
		 SET user_id = COALESCE(EXCLUDED.user_id, agent_beta_waitlist.user_id),
		     email = COALESCE(NULLIF(btrim(agent_beta_waitlist.email), ''), EXCLUDED.email),
		     preferred_assistant = COALESCE(EXCLUDED.preferred_assistant, agent_beta_waitlist.preferred_assistant),
		     updated_at = now()
		 RETURNING id::text, email, preferred_assistant`,
		userID, wallet, effectiveEmail, preferredAssistant,
	).Scan(&waitlistID, &savedEmailRaw, &savedAssistant); err != nil {
		return AgentBetaWaitlistJoinResult{}, err
	}

	var admitted bool
	if err := tx.QueryRow(txCtx,
		`SELECT EXISTS (SELECT 1 FROM agent_beta_access WHERE wallet_address = $1 AND revoked_at IS NULL)`,
		wallet,
	).Scan(&admitted); err != nil {
		return AgentBetaWaitlistJoinResult{}, err
	}
	if err := tx.Commit(txCtx); err != nil {
		return AgentBetaWaitlistJoinResult{}, err
	}

	var savedEmail string
	var hasEmail bool
	if savedEmailRaw != nil {
		if norm, ok := email.NormalizeEmail(*savedEmailRaw); ok {
			savedEmail = norm
			hasEmail = true
		}
	}
	shouldNotify := hasEmail && !admitted && prevEmail == ""

	return AgentBetaWaitlistJoinResult{
		Record: AgentBetaRecord{
			Admitted:           admitted,
			Waitlisted:         true,
			HasEmail:           hasEmail,
			PreferredAssistant: savedAssistant,
		},
		WaitlistID:   waitlistID,
		Email:        savedEmail,
		ShouldNotify: shouldNotify,
	}, nil
}

type AgentBeta struct {
	Store    AgentBetaStore
	GateMode AgentBetaGateMode
	Email    email.Sender
	AppURL   string
	now      func() time.Time
}

type AgentBetaStatusResponse struct {
	Admitted           bool              `json:"admitted"`
	GateMode           AgentBetaGateMode `json:"gateMode"`
	Waitlisted         bool              `json:"waitlisted"`
	HasEmail           bool              `json:"hasEmail"`
	PreferredAssistant *string           `json:"preferredAssistant,omitempty"`
}

type AgentBetaRedeemRequest struct {
	Code string `json:"code"`
}

type AgentBetaWaitlistRequest struct {
	PreferredAssistant *string `json:"preferredAssistant,omitempty"`
	Email              *string `json:"email,omitempty"`
}

type agentBetaStatusOutput struct {
	Body AgentBetaStatusResponse
}

type agentBetaRedeemInput struct {
	SessionInput
	CFIP         string `header:"CF-Connecting-IP"`
	ForwardedFor string `header:"X-Forwarded-For"`
	Raw          rawJSON
}

// RequireAccess enforces binary Private Beta access when GateMode is invite_only.
// Redeeming any valid invite unlocks all shipped agent features.
func (a *AgentBeta) RequireAccess(ctx context.Context, wallet string) error {
	if a == nil || a.GateMode == AgentBetaOpen {
		return nil
	}
	if a.Store == nil {
		return &routeError{Detail: EarnMaxErrorDetail{Code: "agent_beta_unavailable", Message: "Agent beta access check is temporarily unavailable."}, status: http.StatusServiceUnavailable}
	}
	rec, err := a.Store.Status(ctx, wallet)
	if err != nil {
		slog.Warn("agent beta gate check failed", "error", err)
		return &routeError{Detail: EarnMaxErrorDetail{Code: "agent_beta_unavailable", Message: "Agent beta access check is temporarily unavailable."}, status: http.StatusServiceUnavailable}
	}
	if !rec.Admitted {
		return &routeError{Detail: EarnMaxErrorDetail{Code: "agent_beta_required", Message: "External AI Agents are currently in private beta. Redeem an invite code to unlock access."}, status: http.StatusForbidden}
	}
	return nil
}

type agentBetaRoutes struct {
	auth        *Auth
	principal   func(context.Context, SessionInput) (Principal, error)
	cfg         AgentBeta
	walletTries *inviteAttempts
	ipTries     *inviteAttempts
}

func newAgentBetaRoutes(auth *Auth, cfg AgentBeta) agentBetaRoutes {
	if cfg.GateMode == "" {
		cfg.GateMode = AgentBetaInviteOnly
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	var resolve func(context.Context, SessionInput) (Principal, error)
	if auth != nil {
		resolve = auth.Principal
	}
	return agentBetaRoutes{
		auth:        auth,
		principal:   resolve,
		cfg:         cfg,
		walletTries: newInviteAttempts(),
		ipTries:     newInviteAttempts(),
	}
}

func (h agentBetaRoutes) fail(status int, code, message string) error {
	return &routeError{Detail: EarnMaxErrorDetail{Code: code, Message: message}, status: status}
}

func (h agentBetaRoutes) refused(err error) error {
	if refusal, ok := authRefusal(err); ok {
		return refusal
	}
	slog.Warn("agent beta auth failed", "error", err)
	return h.fail(http.StatusServiceUnavailable, "agent_beta_unavailable", "Agent beta access is temporarily unavailable.")
}

func (h agentBetaRoutes) clientIP(in *agentBetaRedeemInput) string {
	if ip := strings.TrimSpace(in.CFIP); ip != "" {
		return ip
	}
	if forwarded := strings.TrimSpace(in.ForwardedFor); forwarded != "" {
		first, _, _ := strings.Cut(forwarded, ",")
		return strings.TrimSpace(first)
	}
	return ""
}

func (h agentBetaRoutes) register(api huma.API) {
	errs := func(codes ...int) map[string]*huma.Response {
		return errorResponses[routeError](api, codes...)
	}

	huma.Register(api, huma.Operation{
		OperationID: "get-agent-beta-status",
		Method:      http.MethodGet,
		Path:        agentBetaStatusPath,
		Summary:     "Private beta admission status for External AI Agents",
		Responses:   errs(401, 409, 503),
	}, func(ctx context.Context, in *sessionRequest) (*agentBetaStatusOutput, error) {
		p, err := h.principal(ctx, in.SessionInput)
		if err != nil {
			return nil, h.refused(err)
		}
		if h.cfg.GateMode == AgentBetaOpen {
			return &agentBetaStatusOutput{Body: AgentBetaStatusResponse{
				Admitted: true,
				GateMode: AgentBetaOpen,
			}}, nil
		}
		rec, err := h.cfg.Store.Status(ctx, p.Wallet.String())
		if err != nil {
			slog.Warn("agent beta status read failed", "error", err)
			return nil, h.fail(http.StatusServiceUnavailable, "agent_beta_unavailable", "Could not check beta access status.")
		}
		return &agentBetaStatusOutput{Body: AgentBetaStatusResponse{
			Admitted:           rec.Admitted,
			GateMode:           h.cfg.GateMode,
			Waitlisted:         rec.Waitlisted,
			HasEmail:           rec.HasEmail,
			PreferredAssistant: rec.PreferredAssistant,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "post-agent-beta-redeem",
		Method:      http.MethodPost,
		Path:        agentBetaRedeemPath,
		Summary:     "Redeem a 6-character Private Beta invite code for External AI Agents",
		Responses:   errs(400, 401, 403, 409, 429, 503),
	}, func(ctx context.Context, in *agentBetaRedeemInput) (*agentBetaStatusOutput, error) {
		p, err := h.principal(ctx, in.SessionInput)
		if err != nil {
			return nil, h.refused(err)
		}
		if h.cfg.GateMode == AgentBetaOpen {
			return &agentBetaStatusOutput{Body: AgentBetaStatusResponse{
				Admitted: true,
				GateMode: AgentBetaOpen,
			}}, nil
		}
		now := h.cfg.now()
		if !h.walletTries.consume(p.Wallet.String(), now) {
			return nil, h.fail(http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again in a few minutes.")
		}
		if ip := h.clientIP(in); ip != "" && !h.ipTries.consume(ip, now) {
			return nil, h.fail(http.StatusTooManyRequests, "rate_limited", "Too many attempts. Try again in a few minutes.")
		}

		var body AgentBetaRedeemRequest
		if json.Unmarshal(in.Raw.data, &body) != nil {
			return nil, h.fail(http.StatusBadRequest, "invalid_code", "Enter a valid 6-character invite code.")
		}
		_, hashHex, ok := NormalizeAgentBetaCode(body.Code)
		if !ok {
			return nil, h.fail(http.StatusBadRequest, "invalid_code", "Enter a valid 6-character invite code.")
		}

		outcome, err := h.cfg.Store.Redeem(ctx, p, hashHex)
		if err != nil {
			slog.Warn("agent beta redeem failed", "error", err)
			return nil, h.fail(http.StatusServiceUnavailable, "agent_beta_unavailable", "Could not verify invite code right now.")
		}
		switch outcome {
		case AgentBetaRedeemAdmitted, AgentBetaRedeemAlreadyAdmitted:
			return &agentBetaStatusOutput{Body: AgentBetaStatusResponse{
				Admitted: true,
				GateMode: h.cfg.GateMode,
			}}, nil
		case AgentBetaRedeemRevoked:
			return nil, h.fail(http.StatusForbidden, "beta_access_revoked", "Private beta access for this account has been revoked.")
		case AgentBetaRedeemExhausted:
			return nil, h.fail(http.StatusConflict, "code_used", "This invite code has already reached its redemption limit.")
		case AgentBetaRedeemExpired:
			return nil, h.fail(http.StatusConflict, "code_expired", "This invite code has expired.")
		case AgentBetaRedeemDisabled:
			return nil, h.fail(http.StatusConflict, "code_disabled", "This invite code is no longer active.")
		default:
			return nil, h.fail(http.StatusBadRequest, "invalid_code", "Invalid invite code.")
		}
	})
	documentJSONBody[AgentBetaRedeemRequest](api, agentBetaRedeemPath)

	huma.Register(api, huma.Operation{
		OperationID: "post-agent-beta-waitlist",
		Method:      http.MethodPost,
		Path:        agentBetaWaitlistPath,
		Summary:     "Join the External AI Agents private beta waitlist",
		Responses:   errs(400, 401, 409, 503),
	}, func(ctx context.Context, in *redeemRequest) (*agentBetaStatusOutput, error) {
		p, err := h.principal(ctx, in.SessionInput)
		if err != nil {
			return nil, h.refused(err)
		}
		var body AgentBetaWaitlistRequest
		if len(in.Raw.data) > 0 && json.Unmarshal(in.Raw.data, &body) != nil {
			return nil, h.fail(http.StatusBadRequest, "invalid_request", "Invalid waitlist request.")
		}
		assistant, ok := normalizePreferredAssistant(body.PreferredAssistant)
		if !ok {
			return nil, h.fail(http.StatusBadRequest, "invalid_assistant", "Choose one of chatgpt, claude, grok, dot, or other.")
		}
		var suppliedEmail *string
		if body.Email != nil && strings.TrimSpace(*body.Email) != "" {
			norm, valid := email.NormalizeEmail(*body.Email)
			if !valid {
				return nil, h.fail(http.StatusBadRequest, "invalid_email", "Enter a valid email address.")
			}
			suppliedEmail = &norm
		}
		res, err := h.cfg.Store.JoinWaitlist(ctx, p, assistant, suppliedEmail)
		if err != nil {
			slog.Warn("agent beta waitlist failed", "error", err)
			return nil, h.fail(http.StatusServiceUnavailable, "agent_beta_unavailable", "Could not join waitlist right now.")
		}
		if res.ShouldNotify && h.cfg.Email != nil && h.cfg.GateMode != AgentBetaOpen {
			var pref string
			if res.Record.PreferredAssistant != nil {
				pref = *res.Record.PreferredAssistant
			}
			msg := email.WaitlistJoinedMessage(res.Email, res.WaitlistID, pref, h.cfg.AppURL)
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), email.DefaultSendTimeout)
			sendErr := h.cfg.Email.Send(sendCtx, msg)
			cancel()
			if sendErr != nil {
				slog.Warn("agent beta waitlist email failed", "wallet", p.Wallet.String(), "waitlist_id", res.WaitlistID, "error", sendErr)
			} else {
				slog.Info("agent beta waitlist email sent", "wallet", p.Wallet.String(), "waitlist_id", res.WaitlistID)
			}
		}
		return &agentBetaStatusOutput{Body: AgentBetaStatusResponse{
			Admitted:           res.Record.Admitted || h.cfg.GateMode == AgentBetaOpen,
			GateMode:           h.cfg.GateMode,
			Waitlisted:         res.Record.Waitlisted,
			HasEmail:           res.Record.HasEmail,
			PreferredAssistant: res.Record.PreferredAssistant,
		}}, nil
	})
	documentJSONBody[AgentBetaWaitlistRequest](api, agentBetaWaitlistPath)
}
