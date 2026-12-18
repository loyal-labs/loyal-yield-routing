package admin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
)

const (
	agentBetaModule       = "agent-beta/actions"
	agentBetaCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	agentBetaCodeLength   = 6
	agentBetaMaxBatch     = 50
	agentBetaMaxUsesCap   = 1000
)

type AgentBetaPage struct {
	GateMode string                 `json:"gateMode"`
	Invites  []AgentBetaInviteRow   `json:"invites" nullable:"false"`
	Access   []AgentBetaAccessRow   `json:"access" nullable:"false"`
	Waitlist []AgentBetaWaitlistRow `json:"waitlist" nullable:"false"`
	Totals   AgentBetaTotals        `json:"totals"`
}

type AgentBetaTotals struct {
	ActiveInvites int `json:"activeInvites"`
	AdmittedUsers int `json:"admittedUsers"`
	RevokedUsers  int `json:"revokedUsers"`
	WaitlistCount int `json:"waitlistCount"`
}

type AgentBetaInviteRow struct {
	ID         string     `json:"id"`
	CodePrefix string     `json:"codePrefix"`
	Label      *string    `json:"label"`
	MaxUses    int        `json:"maxUses"`
	UseCount   int        `json:"useCount"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	CreatedBy  string     `json:"createdBy"`
	DisabledAt *time.Time `json:"disabledAt"`
	CreatedAt  time.Time  `json:"createdAt"`
}

type AgentBetaAccessRow struct {
	ID            string     `json:"id"`
	WalletAddress string     `json:"walletAddress"`
	SettingsPda   string     `json:"settingsPda"`
	InviteLabel   *string    `json:"inviteLabel"`
	InviteQuota   int        `json:"inviteQuota"`
	Note          *string    `json:"note"`
	GrantedAt     time.Time  `json:"grantedAt"`
	RevokedAt     *time.Time `json:"revokedAt"`
}

type AgentBetaWaitlistRow struct {
	ID                 string    `json:"id"`
	WalletAddress      string    `json:"walletAddress"`
	Email              *string   `json:"email"`
	PreferredAssistant *string   `json:"preferredAssistant"`
	Admitted           bool      `json:"admitted"`
	CreatedAt          time.Time `json:"createdAt"`
}

type AgentBetaCreateInvitesResult struct {
	Codes   []string `json:"codes,omitempty"`
	Error   string   `json:"error,omitempty"`
	Success bool     `json:"success,omitempty"`
}

type AgentBetaActionResult struct {
	Error        string `json:"error,omitempty"`
	Success      bool   `json:"success,omitempty"`
	EmailSent    bool   `json:"emailSent,omitempty"`
	EmailWarning string `json:"emailWarning,omitempty"`
}

func sendAgentBetaApprovalEmail(ctx context.Context, d *Deps, wallet, accessID, recipientEmail, preferredAssistant string) (bool, string) {
	normEmail, ok := email.NormalizeEmail(recipientEmail)
	if !ok {
		return false, ""
	}
	if d == nil || d.Email == nil {
		slog.Warn("agent beta approval email skipped: RESEND_API_KEY not configured", "wallet", wallet, "access_id", accessID)
		return false, "Email sending is not configured."
	}
	msg := email.WaitlistApprovedMessage(normEmail, accessID, preferredAssistant, d.AppURL)
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), email.DefaultSendTimeout)
	defer cancel()
	if err := d.Email.Send(sendCtx, msg); err != nil {
		slog.Warn("agent beta approval email failed", "wallet", wallet, "access_id", accessID, "error", err)
		return false, "Notification email failed to send."
	}
	slog.Info("agent beta approval email sent", "wallet", wallet, "access_id", accessID)
	return true, ""
}

func pickFirstValidEmail(candidates ...*string) string {
	for _, raw := range candidates {
		if raw == nil {
			continue
		}
		if norm, ok := email.NormalizeEmail(*raw); ok {
			return norm
		}
	}
	return ""
}

func generateAgentBetaCode() (code, hashHex, prefix string, err error) {
	alphabetLen := big.NewInt(int64(len(agentBetaCodeAlphabet)))
	buf := make([]byte, agentBetaCodeLength)
	for i := range buf {
		n, randErr := rand.Int(rand.Reader, alphabetLen)
		if randErr != nil {
			return "", "", "", fmt.Errorf("generate invite code: %w", randErr)
		}
		buf[i] = agentBetaCodeAlphabet[n.Int64()]
	}
	code = string(buf)
	sum := sha256.Sum256([]byte(code))
	return code, hex.EncodeToString(sum[:]), code[:2] + "****", nil
}

func agentBetaGateMode() string {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("AGENT_BETA_GATE_MODE")), "open") {
		return "open"
	}
	return "invite_only"
}

func loadAgentBeta(ctx context.Context, d *Deps, _ PageRequest) (AgentBetaPage, error) {
	page := AgentBetaPage{
		GateMode: agentBetaGateMode(),
		Invites:  []AgentBetaInviteRow{},
		Access:   []AgentBetaAccessRow{},
		Waitlist: []AgentBetaWaitlistRow{},
	}
	err := d.AppRead(ctx, func(tx pgx.Tx) error {
		inviteRows, err := tx.Query(ctx, `SELECT id::text, code_prefix, label, max_uses, use_count,
  expires_at AT TIME ZONE 'UTC', created_by, disabled_at AT TIME ZONE 'UTC', created_at AT TIME ZONE 'UTC'
FROM agent_beta_invites
ORDER BY created_at DESC
LIMIT 200`)
		if err != nil {
			return err
		}
		page.Invites, err = pgx.CollectRows(inviteRows, pgx.RowToStructByPos[AgentBetaInviteRow])
		if err != nil {
			return err
		}

		accessRows, err := tx.Query(ctx, `SELECT a.id::text, a.wallet_address, a.settings_pda, i.label,
  a.invite_quota, a.note, a.granted_at AT TIME ZONE 'UTC', a.revoked_at AT TIME ZONE 'UTC'
FROM agent_beta_access a
LEFT JOIN agent_beta_invites i ON i.id = a.invite_id
ORDER BY a.granted_at DESC
LIMIT 200`)
		if err != nil {
			return err
		}
		page.Access, err = pgx.CollectRows(accessRows, pgx.RowToStructByPos[AgentBetaAccessRow])
		if err != nil {
			return err
		}

		waitlistRows, err := tx.Query(ctx, `SELECT w.id::text, w.wallet_address, w.email, w.preferred_assistant,
  EXISTS (SELECT 1 FROM agent_beta_access a WHERE a.wallet_address = w.wallet_address AND a.revoked_at IS NULL),
  w.created_at AT TIME ZONE 'UTC'
FROM agent_beta_waitlist w
ORDER BY w.created_at DESC
LIMIT 200`)
		if err != nil {
			return err
		}
		page.Waitlist, err = pgx.CollectRows(waitlistRows, pgx.RowToStructByPos[AgentBetaWaitlistRow])
		return err
	})
	if err != nil {
		return page, err
	}
	now := time.Now().UTC()
	for _, inv := range page.Invites {
		if inv.DisabledAt == nil && inv.UseCount < inv.MaxUses && (inv.ExpiresAt == nil || inv.ExpiresAt.After(now)) {
			page.Totals.ActiveInvites++
		}
	}
	for _, row := range page.Access {
		if row.RevokedAt == nil {
			page.Totals.AdmittedUsers++
		} else {
			page.Totals.RevokedUsers++
		}
	}
	page.Totals.WaitlistCount = len(page.Waitlist)
	return page, nil
}

func parsePositiveBoundedInt(raw string, fallback, minVal, maxVal int) (int, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < minVal || n > maxVal {
		return 0, false
	}
	return n, true
}

func registerAgentBeta(m *Mux) {
	Page(m, "/agent-beta", loadAgentBeta)

	Action(m, agentBetaModule, "createInvites", func(ctx context.Context, d *Deps, call Call) (AgentBetaCreateInvitesResult, error) {
		count, ok := parsePositiveBoundedInt(call.FormValue("count"), 1, 1, agentBetaMaxBatch)
		if !ok {
			return AgentBetaCreateInvitesResult{Error: "Count must be between 1 and 50"}, nil
		}
		maxUses, ok := parsePositiveBoundedInt(call.FormValue("maxUses"), 1, 1, agentBetaMaxUsesCap)
		if !ok {
			return AgentBetaCreateInvitesResult{Error: "Max uses must be between 1 and 1000"}, nil
		}
		var expiresAt *time.Time
		if rawDays := strings.TrimSpace(call.FormValue("expiresInDays")); rawDays != "" {
			days, valid := parsePositiveBoundedInt(rawDays, 0, 1, 365)
			if !valid {
				return AgentBetaCreateInvitesResult{Error: "Expiry days must be between 1 and 365"}, nil
			}
			exp := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
			expiresAt = &exp
		}
		var label *string
		if rawLabel := strings.TrimSpace(call.FormValue("label")); rawLabel != "" {
			label = &rawLabel
		}
		createdBy := strings.TrimSpace(os.Getenv("ADMIN_USER"))
		if createdBy == "" {
			createdBy = "admin"
		}

		codes := make([]string, 0, count)
		err := d.AppWrite(ctx, func(tx pgx.Tx) error {
			for i := 0; i < count; i++ {
				code, hashHex, prefix, genErr := generateAgentBetaCode()
				if genErr != nil {
					return genErr
				}
				if _, err := tx.Exec(ctx, `INSERT INTO agent_beta_invites (code_hash_sha256, code_prefix, label, max_uses, expires_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6)`, hashHex, prefix, label, maxUses, expiresAt, createdBy); err != nil {
					return err
				}
				codes = append(codes, code)
			}
			return nil
		})
		if err != nil {
			return AgentBetaCreateInvitesResult{Error: "Failed to create invite codes"}, nil
		}
		return AgentBetaCreateInvitesResult{Codes: codes, Success: true}, nil
	})

	Action(m, agentBetaModule, "disableInvite", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		id, err := uuidArg(call, 0)
		if err != nil {
			return AgentBetaActionResult{}, err
		}
		err = d.AppWrite(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_beta_invites SET disabled_at = COALESCE(disabled_at, now()) WHERE id = $1`, id)
			return err
		})
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to disable invite"}, nil
		}
		return AgentBetaActionResult{Success: true}, nil
	})

	Action(m, agentBetaModule, "allowlistWallet", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		target := strings.TrimSpace(call.FormValue("target"))
		if target == "" {
			return AgentBetaActionResult{Error: "Enter a Solana wallet address or registered user email"}, nil
		}
		var note *string
		if rawNote := strings.TrimSpace(call.FormValue("note")); rawNote != "" {
			note = &rawNote
		}

		var (
			problem            string
			grantedWallet      string
			accessID           string
			wasActive          bool
			recipientEmail     string
			preferredAssistant string
		)
		err := d.AppWrite(ctx, func(tx pgx.Tx) error {
			var (
				wallet     string
				userID     *string
				settings   string
				appEmail   *string
				waitEmail  *string
				waitAssist *string
			)
			if strings.Contains(target, "@") {
				var uid string
				err := tx.QueryRow(ctx, `SELECT u.id::text, u.subject_address, COALESCE(u.smart_account_address, ''), u.email
FROM app_users u
WHERE lower(u.email) = lower($1) AND u.provider = 'solana'
ORDER BY u.updated_at DESC
LIMIT 1`, target).Scan(&uid, &wallet, &settings, &appEmail)
				if errors.Is(err, pgx.ErrNoRows) {
					problem = "No Loyal user found with that email"
					return nil
				}
				if err != nil {
					return err
				}
				userID = &uid
			} else {
				pk, parseErr := solana.PublicKeyFromBase58(target)
				if parseErr != nil {
					problem = "Invalid Solana wallet address"
					return nil
				}
				wallet = pk.String()
				var uid string
				err := tx.QueryRow(ctx, `SELECT id::text, COALESCE(smart_account_address, ''), email
FROM app_users
WHERE provider = 'solana' AND subject_address = $1`, wallet).Scan(&uid, &settings, &appEmail)
				if err == nil {
					userID = &uid
				} else if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}

			if err := tx.QueryRow(ctx, `SELECT email, preferred_assistant
FROM agent_beta_waitlist
WHERE wallet_address = $1`, wallet).Scan(&waitEmail, &waitAssist); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}

			if err := tx.QueryRow(ctx, `SELECT (revoked_at IS NULL)
FROM agent_beta_access
WHERE wallet_address = $1
FOR UPDATE`, wallet).Scan(&wasActive); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}

			err := tx.QueryRow(ctx, `INSERT INTO agent_beta_access (user_id, wallet_address, settings_pda, note)
VALUES ($1::uuid, $2, $3, $4)
ON CONFLICT (wallet_address) DO UPDATE
SET user_id = COALESCE(EXCLUDED.user_id, agent_beta_access.user_id),
    settings_pda = CASE WHEN EXCLUDED.settings_pda <> '' THEN EXCLUDED.settings_pda ELSE agent_beta_access.settings_pda END,
    note = COALESCE(EXCLUDED.note, agent_beta_access.note),
    revoked_at = NULL
RETURNING id::text`, userID, wallet, settings, note).Scan(&accessID)
			if err != nil {
				return err
			}
			grantedWallet = wallet
			recipientEmail = pickFirstValidEmail(waitEmail, appEmail)
			if waitAssist != nil {
				preferredAssistant = strings.TrimSpace(*waitAssist)
			}
			return nil
		})
		if problem != "" {
			return AgentBetaActionResult{Error: problem}, nil
		}
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to allowlist account"}, nil
		}
		result := AgentBetaActionResult{Success: true}
		if !wasActive && recipientEmail != "" {
			result.EmailSent, result.EmailWarning = sendAgentBetaApprovalEmail(ctx, d, grantedWallet, accessID, recipientEmail, preferredAssistant)
		}
		return result, nil
	})

	Action(m, agentBetaModule, "revokeAccess", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		id, err := uuidArg(call, 0)
		if err != nil {
			return AgentBetaActionResult{}, err
		}
		err = d.AppWrite(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_beta_access SET revoked_at = COALESCE(revoked_at, now()) WHERE id = $1`, id)
			return err
		})
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to revoke beta access"}, nil
		}
		return AgentBetaActionResult{Success: true}, nil
	})

	Action(m, agentBetaModule, "restoreAccess", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		id, err := uuidArg(call, 0)
		if err != nil {
			return AgentBetaActionResult{}, err
		}
		err = d.AppWrite(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_beta_access SET revoked_at = NULL WHERE id = $1`, id)
			return err
		})
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to restore beta access"}, nil
		}
		return AgentBetaActionResult{Success: true}, nil
	})

	Action(m, agentBetaModule, "approveWaitlist", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		id, err := uuidArg(call, 0)
		if err != nil {
			return AgentBetaActionResult{}, err
		}
		var (
			problem            string
			grantedWallet      string
			accessID           string
			wasActive          bool
			recipientEmail     string
			preferredAssistant string
		)
		err = d.AppWrite(ctx, func(tx pgx.Tx) error {
			var (
				userID     *string
				wallet     string
				waitEmail  *string
				waitAssist *string
				appEmail   *string
				settings   string
			)
			err := tx.QueryRow(ctx, `SELECT user_id::text, wallet_address, email, preferred_assistant
FROM agent_beta_waitlist
WHERE id = $1`, id).Scan(&userID, &wallet, &waitEmail, &waitAssist)
			if errors.Is(err, pgx.ErrNoRows) {
				problem = "Waitlist entry not found"
				return nil
			}
			if err != nil {
				return err
			}

			var uid string
			err = tx.QueryRow(ctx, `SELECT id::text, COALESCE(smart_account_address, ''), email
FROM app_users
WHERE provider = 'solana' AND subject_address = $1`, wallet).Scan(&uid, &settings, &appEmail)
			if err == nil {
				if userID == nil {
					userID = &uid
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}

			if err := tx.QueryRow(ctx, `SELECT (revoked_at IS NULL)
FROM agent_beta_access
WHERE wallet_address = $1
FOR UPDATE`, wallet).Scan(&wasActive); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}

			chosenEmail := pickFirstValidEmail(waitEmail, appEmail)
			note := "Waitlist"
			if chosenEmail != "" {
				note = "Waitlist · " + chosenEmail
			}

			err = tx.QueryRow(ctx, `INSERT INTO agent_beta_access (user_id, wallet_address, settings_pda, note)
VALUES ($1::uuid, $2, $3, $4)
ON CONFLICT (wallet_address) DO UPDATE
SET user_id = COALESCE(EXCLUDED.user_id, agent_beta_access.user_id),
    settings_pda = CASE WHEN EXCLUDED.settings_pda <> '' THEN EXCLUDED.settings_pda ELSE agent_beta_access.settings_pda END,
    note = COALESCE(agent_beta_access.note, EXCLUDED.note),
    revoked_at = NULL
RETURNING id::text`, userID, wallet, settings, note).Scan(&accessID)
			if err != nil {
				return err
			}
			grantedWallet = wallet
			recipientEmail = chosenEmail
			if waitAssist != nil {
				preferredAssistant = strings.TrimSpace(*waitAssist)
			}
			return nil
		})
		if problem != "" {
			return AgentBetaActionResult{Error: problem}, nil
		}
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to approve waitlist entry"}, nil
		}
		result := AgentBetaActionResult{Success: true}
		if !wasActive && recipientEmail != "" {
			result.EmailSent, result.EmailWarning = sendAgentBetaApprovalEmail(ctx, d, grantedWallet, accessID, recipientEmail, preferredAssistant)
		}
		return result, nil
	})

	Action(m, agentBetaModule, "dismissWaitlist", func(ctx context.Context, d *Deps, call Call) (AgentBetaActionResult, error) {
		id, err := uuidArg(call, 0)
		if err != nil {
			return AgentBetaActionResult{}, err
		}
		err = d.AppWrite(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM agent_beta_waitlist WHERE id = $1`, id)
			return err
		})
		if err != nil {
			return AgentBetaActionResult{Error: "Failed to dismiss waitlist entry"}, nil
		}
		return AgentBetaActionResult{Success: true}, nil
	})
}
