package webapp

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	walletPushPath    = "/api/push-tokens/debug-send"
	walletPushTimeout = 30 * time.Second
	oneSignalSendURL  = "https://api.onesignal.com/notifications?c=push"
	oneSignalAppsURL  = "https://api.onesignal.com/apps/"
	oneSignalMaxBody  = 1 << 20
	oneSignalRetryGap = time.Second
	// oneSignalMaxSubscriptions caps the devices one wallet push targets (OneSignal allows 20,000).
	oneSignalMaxSubscriptions = 100
)

// pushIdempotencyNamespace is the fixed namespace for deterministic idempotency keys.
var pushIdempotencyNamespace = uuid.MustParse("5b1f3c0e-7a52-4d8e-9c64-2f0a8e6b1d37")

type pushCategory int

const (
	pushCategoryAlerts pushCategory = iota
	pushCategoryEarnings
)

type pushDelivery int

const (
	pushDeliveryNow pushDelivery = iota
	pushDeliveryIntelligent
)

type OneSignalConfig struct {
	AppID, RESTAPIKey, EarningsChannelID, AlertsChannelID string
}

type WalletPush struct {
	Secret string
	HTTP   *http.Client

	cfg           OneSignalConfig
	url           string
	appsURL       string
	retryDelay    time.Duration
	subscriptions func(ctx context.Context, wallet string) ([]string, error)
	expoTokens    func(ctx context.Context, wallet string) ([]string, error)
	removeExpo    func(ctx context.Context, wallet string, tokens []string) error
	expoURL       string
}

// NewWalletPush prefers authenticated OneSignal registrations. Wallets that have not
// registered with OneSignal keep receiving pushes through their existing Expo tokens.
// It never targets the client-chosen OneSignal external_id, or switches providers
// after attempting delivery. Only a PushList can ask for labelledDevices.
func NewWalletPush(appDB *pgxpool.Pool, cfg OneSignalConfig, secret string) *WalletPush {
	p := &WalletPush{Secret: secret, HTTP: http.DefaultClient, cfg: cfg, url: oneSignalSendURL, appsURL: oneSignalAppsURL, retryDelay: oneSignalRetryGap, expoURL: expoSendURL}
	read := func(ctx context.Context, wallet, provider string) ([]string, error) {
		rows, err := appDB.Query(ctx, `SELECT token FROM push_tokens WHERE wallet_public_key = $1 AND provider = $2 ORDER BY updated_at DESC LIMIT $3`,
			wallet, provider, oneSignalMaxSubscriptions)
		if err != nil {
			return nil, fmt.Errorf("read push subscriptions: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read push subscriptions: %w", err)
		}
		return ids, nil
	}
	p.subscriptions = func(ctx context.Context, wallet string) ([]string, error) {
		return read(ctx, wallet, pushProviderOneSignal)
	}
	p.expoTokens = func(ctx context.Context, wallet string) ([]string, error) {
		tokens, err := read(ctx, wallet, pushProviderExpo)
		if err != nil {
			return nil, err
		}
		valid := tokens[:0]
		for _, token := range tokens {
			if validExpoToken(token) {
				valid = append(valid, token)
			}
		}
		return valid, nil
	}
	p.removeExpo = func(ctx context.Context, wallet string, tokens []string) error {
		_, err := appDB.Exec(ctx, `DELETE FROM push_tokens WHERE wallet_public_key = $1 AND provider = 'expo' AND token = ANY($2::text[])`, wallet, tokens)
		return err
	}
	return p
}

func (p *WalletPush) earningsChannelSet() bool {
	return p.cfg.EarningsChannelID != ""
}

func pushIdempotencyKey(name string) string {
	if name == "" {
		return uuid.NewString()
	}
	return uuid.NewSHA1(pushIdempotencyNamespace, []byte(name)).String()
}

type oneSignalText struct {
	EN string `json:"en"`
}

type oneSignalRequest struct {
	AppID            string          `json:"app_id"`
	TargetChannel    string          `json:"target_channel"`
	SubscriptionIDs  []string        `json:"include_subscription_ids"`
	Headings         oneSignalText   `json:"headings"`
	Contents         oneSignalText   `json:"contents"`
	Data             json.RawMessage `json:"data,omitempty"`
	AndroidChannelID string          `json:"android_channel_id,omitempty"`
	DelayedOption    string          `json:"delayed_option,omitempty"`
	IdempotencyKey   string          `json:"idempotency_key"`
}

// registered includes legacy Expo devices, so the cron keeps their existing delivery
// path without spending claims for wallets that have no registered device.
func (p *WalletPush) registered(ctx context.Context, wallet string) (bool, error) {
	ids, err := p.subscriptions(ctx, wallet)
	if err != nil || len(ids) > 0 {
		return len(ids) > 0, err
	}
	tokens, err := p.expoTokens(ctx, wallet)
	return len(tokens) > 0, err
}

// SendAgentAlert dispatches an immediate high-priority push notification on the
// Alerts channel via OneSignal (primary) or Expo (legacy fallback).
func (p *WalletPush) SendAgentAlert(ctx context.Context, wallet, title, body, route, idempotencyName string) (bool, error) {
	if p == nil {
		return false, nil
	}
	return p.sendToWallet(ctx, wallet, autodepositWalletPush{
		Title:           title,
		Body:            body,
		Route:           route,
		Category:        pushCategoryAlerts,
		Delivery:        pushDeliveryNow,
		IdempotencyName: idempotencyName,
	}, nil)
}

// sendToWallet reports whether the selected provider accepted at least one device.
// A partial Expo acceptance can return both true and an error; callers must not retry it.
func (p *WalletPush) sendToWallet(ctx context.Context, wallet string, msg autodepositWalletPush, data json.RawMessage) (bool, error) {
	_, sent, err := p.deliver(ctx, wallet, msg, data)
	return sent, err
}

// deliver is sendToWallet plus OneSignal's notification id, which Expo sends do not have.
func (p *WalletPush) deliver(ctx context.Context, wallet string, msg autodepositWalletPush, data json.RawMessage) (id string, sent bool, err error) {
	ids, err := p.subscriptions(ctx, wallet)
	if err != nil {
		return "", false, err
	}
	if data == nil && msg.Route != "" {
		data, _ = json.Marshal(map[string]string{"route": msg.Route})
	}
	if len(ids) == 0 {
		tokens, err := p.expoTokens(ctx, wallet)
		if err != nil || len(tokens) == 0 {
			return "", false, err
		}
		sent, err := p.sendExpo(ctx, wallet, tokens, msg, data)
		return "", sent, err
	}
	return p.deliverOneSignal(ctx, ids, msg, data)
}

// labelledDevices returns the subscribed phones that carry the wallet as their
// OneSignal external_id. The app sets that label itself, so it does not prove
// who holds the phone.
func (p *WalletPush) labelledDevices(ctx context.Context, wallet string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, autodepositPushSendTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.appsURL+url.PathEscape(p.cfg.AppID)+"/users/by/external_id/"+url.PathEscape(wallet), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Key "+p.cfg.RESTAPIKey)
	response, err := p.HTTP.Do(request)
	if err != nil {
		return nil, errors.New("OneSignal user lookup failed")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("OneSignal user lookup failed with %d", response.StatusCode)
	}
	var user struct {
		Subscriptions []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Enabled bool   `json:"enabled"`
		} `json:"subscriptions"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, oneSignalMaxBody)).Decode(&user); err != nil {
		return nil, fmt.Errorf("OneSignal user lookup: %w", err)
	}
	var ids []string
	for _, device := range user.Subscriptions {
		if device.Enabled && device.ID != "" && (device.Type == "AndroidPush" || device.Type == "iOSPush") && len(ids) < oneSignalMaxSubscriptions {
			ids = append(ids, device.ID)
		}
	}
	return ids, nil
}

func (p *WalletPush) deliverOneSignal(ctx context.Context, ids []string, msg autodepositWalletPush, data json.RawMessage) (id string, sent bool, err error) {
	if data == nil && msg.Route != "" {
		data, _ = json.Marshal(map[string]string{"route": msg.Route})
	}
	req := oneSignalRequest{
		AppID:           p.cfg.AppID,
		TargetChannel:   "push",
		SubscriptionIDs: ids,
		Headings:        oneSignalText{EN: msg.Title},
		Contents:        oneSignalText{EN: msg.Body},
		Data:            data,
		IdempotencyKey:  pushIdempotencyKey(msg.IdempotencyName),
	}
	req.AndroidChannelID = p.cfg.AlertsChannelID
	if msg.Category == pushCategoryEarnings {
		req.AndroidChannelID = p.cfg.EarningsChannelID
	}
	if msg.Delivery == pushDeliveryIntelligent {
		req.DelayedOption = "last-active"
	}
	var payload bytes.Buffer
	encoder := json.NewEncoder(&payload)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(req); err != nil {
		return "", false, err
	}
	body := bytes.TrimRight(payload.Bytes(), "\n")

	id, err = p.post(ctx, body)
	return id, err == nil && id != "", err
}

func (p *WalletPush) post(ctx context.Context, body []byte) (string, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(p.retryDelay):
			}
		}
		id, retryable, err := p.postOnce(ctx, body)
		if err == nil {
			return id, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			break
		}
	}
	return "", lastErr
}

func (p *WalletPush) postOnce(ctx context.Context, body []byte) (id string, retryable bool, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Key "+p.cfg.RESTAPIKey)
	response, err := p.HTTP.Do(request)
	if err != nil {
		// net/http errors wrap only the URL, never the headers.
		return "", true, fmt.Errorf("OneSignal request failed: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, oneSignalMaxBody))
	_ = response.Body.Close()
	if err != nil {
		return "", true, fmt.Errorf("OneSignal read response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		retry := response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
		return "", retry, fmt.Errorf("OneSignal API failed with %d: %s", response.StatusCode, raw)
	}
	var parsed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", false, fmt.Errorf("OneSignal response: %w", err)
	}
	return parsed.ID, false, nil
}

type WalletPushRequest struct {
	_               struct{}       `additionalProperties:"true"`
	WalletPublicKey string         `json:"walletPublicKey,omitempty"`
	Title           string         `json:"title,omitempty"`
	Body            string         `json:"body,omitempty"`
	Data            map[string]any `json:"data,omitempty"`
}

type WalletPushSent struct {
	Success bool `json:"success"`
	SentTo  int  `json:"sentTo"`
}

type WalletPushError struct {
	Message string `json:"error"`
	SentTo  *int   `json:"sentTo,omitempty"`
	status  int
}

func (e *WalletPushError) Error() string  { return e.Message }
func (e *WalletPushError) GetStatus() int { return e.status }

var (
	errWalletPushUnauthorized = &WalletPushError{Message: "Unauthorized", status: http.StatusUnauthorized}
	errWalletPushJSON         = &WalletPushError{Message: "Invalid JSON", status: http.StatusBadRequest}
	errWalletPushFields       = &WalletPushError{Message: "walletPublicKey, title, and body are required", status: http.StatusBadRequest}
	errWalletPushNoTokens     = &WalletPushError{Message: "No push tokens registered for this wallet", SentTo: new(int), status: http.StatusNotFound}
	errWalletPushFailed       = &WalletPushError{Message: "Failed to send push notification", status: http.StatusInternalServerError}
)

type walletPushRequest struct {
	Authorization string `header:"Authorization"`
	Raw           rawJSON
}

type walletPushOutput struct{ Body WalletPushSent }

func authorizedWalletPush(secret, header string) bool {
	if header == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte("Bearer "+secret), []byte(header)) == 1
}

func walletPushFields(raw []byte) (wallet, title, body string, data json.RawMessage, err *WalletPushError) {
	if !json.Valid(raw) {
		return "", "", "", nil, errWalletPushJSON
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	text := func(name string) string {
		var s string
		_ = json.Unmarshal(fields[name], &s)
		return s
	}
	wallet, title, body = text("walletPublicKey"), text("title"), text("body")
	if wallet == "" || title == "" || body == "" {
		return "", "", "", nil, errWalletPushFields
	}
	if trimmed := bytes.TrimSpace(fields["data"]); strings.HasPrefix(string(trimmed), "{") {
		var compact bytes.Buffer
		if json.Compact(&compact, trimmed) == nil {
			data = compact.Bytes()
		}
	}
	return wallet, title, body, data, nil
}

func registerWalletPush(api huma.API, push *WalletPush) {
	responses := errorResponses[WalletPushError](api, 400, 401, 404, 500)
	huma.Register(api, huma.Operation{
		OperationID: "post-wallet-push",
		Method:      http.MethodPost,
		Path:        walletPushPath,
		Summary:     "Send a push notification to every device registered for a wallet",
		Responses:   responses,
	}, func(ctx context.Context, in *walletPushRequest) (*walletPushOutput, error) {
		if !authorizedWalletPush(push.Secret, in.Authorization) {
			return nil, errWalletPushUnauthorized
		}
		wallet, title, body, data, refused := walletPushFields(in.Raw.data)
		if refused != nil {
			return nil, refused
		}
		ctx, cancel := context.WithTimeout(ctx, walletPushTimeout)
		defer cancel()
		sent, err := push.sendToWallet(ctx, wallet, autodepositWalletPush{Title: title, Body: body}, data)
		if err != nil {
			slog.WarnContext(ctx, "[wallet-push] debug-send failed", "error", err.Error(), "walletAddress", wallet)
			if !sent {
				return nil, errWalletPushFailed
			}
		}
		if !sent {
			return nil, errWalletPushNoTokens
		}
		return &walletPushOutput{WalletPushSent{Success: true, SentTo: 1}}, nil
	})
	documentJSONBody[WalletPushRequest](api, walletPushPath)
}
