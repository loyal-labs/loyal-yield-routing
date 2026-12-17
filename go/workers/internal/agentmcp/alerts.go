package agentmcp

import (
	"context"
	"fmt"
	"log/slog"
)

// AlertPayload describes a user-facing notification for an agent approval
// request or completed action.
type AlertPayload struct {
	WalletAddress   string
	IntentID        string
	IdempotencyName string
	Title           string
	Body            string
	Route           string // e.g. /app/agent-approve/<id> or /app/agents
	DeepLinkURL     string // full https://app.askloyal.com/... URL
}

// AlertDispatcher sends mobile push (OneSignal/Expo) and/or transactional email
// fallback for web-only Privy users. It returns the list of channels that
// accepted delivery (always augmented with "chat_link" by the caller).
type AlertDispatcher interface {
	SendApprovalAlert(ctx context.Context, payload AlertPayload) []string
	SendActionReceipt(ctx context.Context, payload AlertPayload) []string
}

type PushSenderFunc func(ctx context.Context, payload AlertPayload) (delivered bool, err error)
type EmailSenderFunc func(ctx context.Context, payload AlertPayload) (delivered bool, err error)

// MultiChannelAlertDispatcher prefers mobile push (OneSignal / Expo via
// WalletPush) and falls back to transactional email when no mobile device is
// registered (web-only Privy users).
type MultiChannelAlertDispatcher struct {
	SendPush  PushSenderFunc
	SendEmail EmailSenderFunc
}

func (d *MultiChannelAlertDispatcher) dispatch(ctx context.Context, payload AlertPayload) []string {
	channels := []string{"chat_link"}
	pushed := false
	if d != nil && d.SendPush != nil {
		ok, err := d.SendPush(ctx, payload)
		if err != nil {
			slog.Warn("agent alert mobile push failed", "wallet", payload.WalletAddress, "intent", payload.IntentID, "error", err)
		} else if ok {
			pushed = true
			channels = append(channels, "mobile_push")
		}
	}
	if !pushed && d != nil && d.SendEmail != nil {
		ok, err := d.SendEmail(ctx, payload)
		if err != nil {
			slog.Warn("agent alert email fallback failed", "wallet", payload.WalletAddress, "intent", payload.IntentID, "error", err)
		} else if ok {
			channels = append(channels, "email")
		}
	}
	return channels
}

func (d *MultiChannelAlertDispatcher) SendApprovalAlert(ctx context.Context, payload AlertPayload) []string {
	return d.dispatch(ctx, payload)
}

func (d *MultiChannelAlertDispatcher) SendActionReceipt(ctx context.Context, payload AlertPayload) []string {
	return d.dispatch(ctx, payload)
}

func buildApprovalAlertPayload(appOrigin string, intent ApprovalIntent) AlertPayload {
	route := "/app/agent-approve/" + intent.ID
	agent := intent.AgentName
	if agent == "" {
		agent = "Your AI assistant"
	}
	return AlertPayload{
		WalletAddress:   intent.WalletAddress,
		IntentID:        intent.ID,
		IdempotencyName: "agent-approval:" + intent.ID,
		Title:           fmt.Sprintf("%s requested approval", agent),
		Body:            fmt.Sprintf("%s — Review and sign in Loyal.", intent.ActionTitle),
		Route:           route,
		DeepLinkURL:     appOrigin + route,
	}
}

func buildReceiptAlertPayload(appOrigin string, intent ApprovalIntent) AlertPayload {
	route := "/app/agents?view=hub"
	agent := intent.AgentName
	if agent == "" {
		agent = "AI assistant"
	}
	return AlertPayload{
		WalletAddress:   intent.WalletAddress,
		IntentID:        intent.ID,
		IdempotencyName: "agent-receipt:" + intent.ID,
		Title:           fmt.Sprintf("%s action submitted", agent),
		Body:            fmt.Sprintf("%s is confirmed. Open Loyal to view or pause agents.", intent.ActionTitle),
		Route:           route,
		DeepLinkURL:     appOrigin + route,
	}
}
