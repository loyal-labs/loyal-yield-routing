package email

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeEmail(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"Alice@Example.COM", "alice@example.com"},
		{"  bob+tag@sub.askloyal.com  ", "bob+tag@sub.askloyal.com"},
		{"a.b-c_d@x.io", "a.b-c_d@x.io"},
	}
	for _, tc := range valid {
		got, ok := NormalizeEmail(tc.in)
		if !ok || got != tc.want {
			t.Errorf("NormalizeEmail(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"not-an-email",
		"foo@localhost",
		"foo@.example.com",
		"foo@example.c",
		".foo@example.com",
		"foo..bar@example.com",
		"Alice <alice@example.com>",
		"foo@example.com\r\nBcc: evil@example.com",
		"foo bar@example.com",
	}
	for _, in := range invalid {
		if got, ok := NormalizeEmail(in); ok {
			t.Errorf("NormalizeEmail(%q) = (%q, true), want invalid", in, got)
		}
	}
}

func TestResendClientSend(t *testing.T) {
	var (
		gotAuth        string
		gotIdempotency string
		gotBody        map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdempotency = r.Header.Get("Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"em_123"}`))
	}))
	defer srv.Close()

	client := NewResendClient("re_test_key", "")
	client.APIURL = srv.URL
	client.HTTP = srv.Client()

	msg := WaitlistJoinedMessage("User@Example.com", "wl-1", "claude", "https://app.askloyal.com/")
	if err := client.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotAuth != "Bearer re_test_key" {
		t.Fatalf("auth = %q, want Bearer re_test_key", gotAuth)
	}
	if !strings.HasPrefix(gotIdempotency, "agent-beta-waitlist-joined:wl-1:") {
		t.Fatalf("idempotency key = %q", gotIdempotency)
	}
	if gotBody["from"] != DefaultFrom {
		t.Fatalf("from = %v, want %q", gotBody["from"], DefaultFrom)
	}
	toSlice, _ := gotBody["to"].([]any)
	if len(toSlice) != 1 || toSlice[0] != "user@example.com" {
		t.Fatalf("to = %v, want [user@example.com]", gotBody["to"])
	}
	if !strings.Contains(gotBody["text"].(string), "Claude") {
		t.Fatalf("expected Claude in text body: %s", gotBody["text"])
	}
	if !strings.Contains(gotBody["html"].(string), "https://app.askloyal.com/app/agents") {
		t.Fatalf("expected agents url in html body")
	}
	if !strings.Contains(gotBody["html"].(string), "#F9363C") {
		t.Fatalf("expected Loyal signature red button in html body")
	}
	if !strings.Contains(gotBody["html"].(string), "https://app.askloyal.com/email/agent-beta-mascot.png") {
		t.Fatalf("expected mascot PNG url in html body")
	}
}

func TestWaitlistApprovedMessageEscapesAndFormats(t *testing.T) {
	msg := WaitlistApprovedMessage("tester@askloyal.com", "acc-9", "other", "")
	if msg.Subject != "Your Loyal AI Agents access is ready" {
		t.Fatalf("subject = %q", msg.Subject)
	}
	if strings.Contains(strings.ToLower(msg.Text), "other") {
		t.Fatalf("other assistant should not be rendered literally: %s", msg.Text)
	}
	if !strings.Contains(msg.Text, "https://app.askloyal.com/app/agents") {
		t.Fatalf("expected default app url in text: %s", msg.Text)
	}
	if !strings.HasPrefix(msg.IdempotencyKey, "agent-beta-approved:acc-9:") {
		t.Fatalf("idempotency key = %q", msg.IdempotencyKey)
	}
}

func TestResendClientSurfacesAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"domain not verified"}`))
	}))
	defer srv.Close()

	client := NewResendClient("re_test_key", "")
	client.APIURL = srv.URL
	client.HTTP = srv.Client()

	err := client.Send(context.Background(), Message{
		To:      "tester@askloyal.com",
		Subject: "Test",
		Text:    "Hello",
	})
	if err == nil || !strings.Contains(err.Error(), "domain not verified") {
		t.Fatalf("want domain not verified error, got %v", err)
	}
}
