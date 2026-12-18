package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

const (
	DefaultResendAPIURL = "https://api.resend.com/emails"
	DefaultFrom         = "Loyal <hello@askloyal.com>"
	DefaultAppURL       = "https://app.askloyal.com"
	DefaultSendTimeout  = 5 * time.Second
)

type Message struct {
	From           string
	To             string
	ReplyTo        string
	Subject        string
	Text           string
	HTML           string
	IdempotencyKey string
}

type Sender interface {
	Send(ctx context.Context, msg Message) error
}

type ResendClient struct {
	APIKey      string
	DefaultFrom string
	APIURL      string
	HTTP        *http.Client
}

// NewResendClient returns a configured Resend sender, or nil when apiKey is empty.
func NewResendClient(apiKey, defaultFrom string) *ResendClient {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil
	}
	from := strings.TrimSpace(defaultFrom)
	if from == "" {
		from = DefaultFrom
	}
	return &ResendClient{
		APIKey:      key,
		DefaultFrom: from,
		APIURL:      DefaultResendAPIURL,
		HTTP:        &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *ResendClient) Send(ctx context.Context, msg Message) error {
	if c == nil || strings.TrimSpace(c.APIKey) == "" {
		return errors.New("resend api key not configured")
	}
	to, ok := NormalizeEmail(msg.To)
	if !ok {
		return errors.New("invalid recipient email")
	}
	from := strings.TrimSpace(msg.From)
	if from == "" {
		from = strings.TrimSpace(c.DefaultFrom)
	}
	if from == "" {
		from = DefaultFrom
	}
	subject := strings.TrimSpace(msg.Subject)
	if subject == "" {
		return errors.New("email subject is required")
	}
	if strings.TrimSpace(msg.Text) == "" && strings.TrimSpace(msg.HTML) == "" {
		return errors.New("email body is required")
	}

	payload := struct {
		From    string   `json:"from"`
		To      []string `json:"to"`
		ReplyTo string   `json:"reply_to,omitempty"`
		Subject string   `json:"subject"`
		Text    string   `json:"text,omitempty"`
		HTML    string   `json:"html,omitempty"`
	}{
		From:    from,
		To:      []string{to},
		ReplyTo: strings.TrimSpace(msg.ReplyTo),
		Subject: subject,
		Text:    msg.Text,
		HTML:    msg.HTML,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal resend payload: %w", err)
	}

	apiURL := strings.TrimSpace(c.APIURL)
	if apiURL == "" {
		apiURL = DefaultResendAPIURL
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("build resend request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.APIKey))
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(msg.IdempotencyKey); key != "" {
		if len(key) > 256 {
			key = key[:256]
		}
		req.Header.Set("Idempotency-Key", key)
	}

	res, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("resend request: %w", err)
	}
	defer res.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(res.Body, 8<<10))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var apiErr struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(respBody, &apiErr) == nil && strings.TrimSpace(apiErr.Message) != "" {
			return fmt.Errorf("resend status %d: %s", res.StatusCode, strings.TrimSpace(apiErr.Message))
		}
		return fmt.Errorf("resend status %d", res.StatusCode)
	}
	return nil
}

// NormalizeEmail validates a bare email address (no display name, no angle brackets)
// and returns it trimmed and lowercased.
func NormalizeEmail(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 254 {
		return "", false
	}
	if strings.ContainsAny(trimmed, " \t\r\n<>\"(),;:\\") {
		return "", false
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Name != "" || addr.Address != trimmed {
		return "", false
	}
	local, domain, ok := strings.Cut(trimmed, "@")
	if !ok || local == "" || len(local) > 64 || domain == "" || len(domain) > 253 {
		return "", false
	}
	if strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return "", false
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "", false
	}
	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", false
		}
	}
	if len(labels[len(labels)-1]) < 2 {
		return "", false
	}
	return strings.ToLower(trimmed), true
}
