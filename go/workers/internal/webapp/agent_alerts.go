package webapp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
)

const defaultResendAPIURL = email.DefaultResendAPIURL

type AgentEmailConfig struct {
	ResendAPIKey string
	From         string
	APIURL       string
	HTTP         *http.Client
	LookupEmail  func(ctx context.Context, wallet string) (string, error)
}

func lookupWalletEmail(appDB *pgxpool.Pool) func(ctx context.Context, wallet string) (string, error) {
	if appDB == nil {
		return nil
	}
	return func(ctx context.Context, wallet string) (string, error) {
		tx, err := appDB.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return "", err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = 10000"); err != nil {
			return "", err
		}
		var email *string
		err = tx.QueryRow(ctx, `
			SELECT u.email
			FROM app_user_wallets w
			JOIN app_users u ON u.id = w.user_id
			WHERE w.wallet_address = $1
			  AND u.email IS NOT NULL
			  AND length(trim(u.email)) > 0
			ORDER BY w.last_used_at DESC
			LIMIT 1
		`, wallet).Scan(&email)
		if err != nil {
			if err == pgx.ErrNoRows {
				return "", nil
			}
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		if email == nil {
			return "", nil
		}
		return strings.TrimSpace(*email), nil
	}
}

// NewAgentAlertDispatcher wires Loyal's existing WalletPush (OneSignal primary,
// Expo fallback) together with transactional email fallback for web-only Privy
// users who have no mobile push subscription.
func NewAgentAlertDispatcher(appDB *pgxpool.Pool, push *WalletPush, emailCfg AgentEmailConfig) agentmcp.AlertDispatcher {
	lookup := emailCfg.LookupEmail
	if lookup == nil {
		lookup = lookupWalletEmail(appDB)
	}
	apiURL := strings.TrimSpace(emailCfg.APIURL)
	if apiURL == "" {
		apiURL = defaultResendAPIURL
	}
	from := strings.TrimSpace(emailCfg.From)
	if from == "" {
		from = "Loyal Security <alerts@askloyal.com>"
	}
	httpClient := emailCfg.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	var sendPush agentmcp.PushSenderFunc
	if push != nil {
		sendPush = func(ctx context.Context, payload agentmcp.AlertPayload) (bool, error) {
			pCtx, cancel := context.WithTimeout(ctx, walletPushTimeout)
			defer cancel()
			return push.SendAgentAlert(pCtx, payload.WalletAddress, payload.Title, payload.Body, payload.Route, payload.IdempotencyName)
		}
	}

	var sendEmail agentmcp.EmailSenderFunc
	if client := email.NewResendClient(emailCfg.ResendAPIKey, from); client != nil && lookup != nil {
		client.APIURL = apiURL
		client.HTTP = httpClient
		sendEmail = func(ctx context.Context, payload agentmcp.AlertPayload) (bool, error) {
			to, err := lookup(ctx, payload.WalletAddress)
			if err != nil || to == "" {
				return false, err
			}
			textBody := fmt.Sprintf("%s\n\nOpen in Loyal: %s\n\nIf you did not initiate this request, reject it or pause all AI agents in Loyal Settings.", payload.Body, payload.DeepLinkURL)
			if err := client.Send(ctx, email.Message{
				From:           from,
				To:             to,
				Subject:        payload.Title,
				Text:           textBody,
				IdempotencyKey: payload.IdempotencyName,
			}); err != nil {
				return false, err
			}
			return true, nil
		}
	}

	return &agentmcp.MultiChannelAlertDispatcher{
		SendPush:  sendPush,
		SendEmail: sendEmail,
	}
}
