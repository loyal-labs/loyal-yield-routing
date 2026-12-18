package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
)

func TestGenerateAgentBetaCodeMatchesFormatAndHashes(t *testing.T) {
	pattern := regexp.MustCompile(`^[A-Z0-9]{6}$`)
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		code, hashHex, prefix, err := generateAgentBetaCode()
		if err != nil {
			t.Fatalf("generateAgentBetaCode: %v", err)
		}
		if !pattern.MatchString(code) {
			t.Fatalf("generated code %q does not match ^[A-Z0-9]{6}$", code)
		}
		if prefix != code[:2]+"****" {
			t.Fatalf("prefix = %q, want %q", prefix, code[:2]+"****")
		}
		sum := sha256.Sum256([]byte(code))
		if want := hex.EncodeToString(sum[:]); hashHex != want {
			t.Fatalf("hash = %q, want %q", hashHex, want)
		}
		seen[code] = true
	}
	if len(seen) < 60 {
		t.Fatalf("expected distinct random codes, got %d/64 unique", len(seen))
	}
}

func TestParsePositiveBoundedInt(t *testing.T) {
	if got, ok := parsePositiveBoundedInt("", 5, 1, 50); !ok || got != 5 {
		t.Fatalf("empty fallback = (%d, %v), want (5, true)", got, ok)
	}
	if _, ok := parsePositiveBoundedInt("0", 1, 1, 50); ok {
		t.Fatal("expected 0 to fail min bound")
	}
	if _, ok := parsePositiveBoundedInt("51", 1, 1, 50); ok {
		t.Fatal("expected 51 to fail max bound")
	}
	if got, ok := parsePositiveBoundedInt("10", 1, 1, 50); !ok || got != 10 {
		t.Fatalf("valid int = (%d, %v), want (10, true)", got, ok)
	}
}

type fakeAdminEmailSender struct {
	sent []email.Message
	err  error
}

func (f *fakeAdminEmailSender) Send(_ context.Context, msg email.Message) error {
	f.sent = append(f.sent, msg)
	return f.err
}

func TestSendAgentBetaApprovalEmail(t *testing.T) {
	// Missing email skips silently
	sender := &fakeAdminEmailSender{}
	deps := &Deps{Email: sender, AppURL: "https://app.askloyal.com"}
	if sent, warn := sendAgentBetaApprovalEmail(context.Background(), deps, "wallet1", "acc-1", "", "chatgpt"); sent || warn != "" {
		t.Fatalf("empty email = (%v, %q), want (false, \"\")", sent, warn)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("expected 0 sends for empty email, got %d", len(sender.sent))
	}

	// Unconfigured sender warns without failing
	if sent, warn := sendAgentBetaApprovalEmail(context.Background(), &Deps{}, "wallet1", "acc-1", "a@example.com", "claude"); sent || warn == "" {
		t.Fatalf("nil sender = (%v, %q), want (false, non-empty warning)", sent, warn)
	}

	// Configured sender delivers approval email with assistant & idempotency key
	sent, warn := sendAgentBetaApprovalEmail(context.Background(), deps, "wallet1", "acc-2", "Tester@Example.com", "claude")
	if !sent || warn != "" {
		t.Fatalf("valid send = (%v, %q), want (true, \"\")", sent, warn)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected 1 send, got %d", len(sender.sent))
	}
	msg := sender.sent[0]
	if msg.To != "tester@example.com" || !strings.Contains(msg.Text, "Claude") || !strings.HasPrefix(msg.IdempotencyKey, "agent-beta-approved:acc-2:") {
		t.Fatalf("unexpected approval email: %+v", msg)
	}

	// Delivery failure surfaces non-fatal warning
	failing := &fakeAdminEmailSender{err: errors.New("resend unavailable")}
	if sent, warn := sendAgentBetaApprovalEmail(context.Background(), &Deps{Email: failing}, "wallet1", "acc-3", "tester@example.com", "grok"); sent || warn == "" {
		t.Fatalf("failing send = (%v, %q), want (false, non-empty warning)", sent, warn)
	}
}
