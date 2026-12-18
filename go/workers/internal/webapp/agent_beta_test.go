package webapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
)

type fakeAgentBetaInvite struct {
	maxUses    int
	useCount   int
	expiresAt  *time.Time
	disabledAt *time.Time
}

type fakeAgentBetaStore struct {
	mu             sync.Mutex
	invites        map[string]*fakeAgentBetaInvite
	admitted       map[string]bool
	revoked        map[string]bool
	waitlist       map[string]*string
	waitlistEmails map[string]string
	appEmails      map[string]string
}

func newFakeAgentBetaStore() *fakeAgentBetaStore {
	return &fakeAgentBetaStore{
		invites:        map[string]*fakeAgentBetaInvite{},
		admitted:       map[string]bool{},
		revoked:        map[string]bool{},
		waitlist:       map[string]*string{},
		waitlistEmails: map[string]string{},
		appEmails:      map[string]string{},
	}
}

func (s *fakeAgentBetaStore) addCode(code string, maxUses int, expiresAt, disabledAt *time.Time) {
	_, hash, ok := NormalizeAgentBetaCode(code)
	if !ok {
		panic("invalid test code " + code)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invites[hash] = &fakeAgentBetaInvite{maxUses: maxUses, expiresAt: expiresAt, disabledAt: disabledAt}
}

func (s *fakeAgentBetaStore) Status(_ context.Context, wallet string) (AgentBetaRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	assistant, waitlisted := s.waitlist[wallet]
	hasEmail := s.waitlistEmails[wallet] != "" || s.appEmails[wallet] != ""
	return AgentBetaRecord{
		Admitted:           s.admitted[wallet] && !s.revoked[wallet],
		Waitlisted:         waitlisted,
		HasEmail:           hasEmail,
		PreferredAssistant: assistant,
	}, nil
}

func (s *fakeAgentBetaStore) Redeem(_ context.Context, p Principal, codeHash string) (AgentBetaRedeemOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wallet := p.Wallet.String()
	if s.revoked[wallet] {
		return AgentBetaRedeemRevoked, nil
	}
	if s.admitted[wallet] {
		return AgentBetaRedeemAlreadyAdmitted, nil
	}
	inv, ok := s.invites[codeHash]
	if !ok {
		return AgentBetaRedeemInvalid, nil
	}
	if inv.disabledAt != nil {
		return AgentBetaRedeemDisabled, nil
	}
	if inv.expiresAt != nil && !inv.expiresAt.After(time.Now().UTC()) {
		return AgentBetaRedeemExpired, nil
	}
	if inv.useCount >= inv.maxUses {
		return AgentBetaRedeemExhausted, nil
	}
	inv.useCount++
	s.admitted[wallet] = true
	return AgentBetaRedeemAdmitted, nil
}

func (s *fakeAgentBetaStore) JoinWaitlist(_ context.Context, p Principal, preferredAssistant, suppliedEmail *string) (AgentBetaWaitlistJoinResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wallet := p.Wallet.String()
	if preferredAssistant != nil {
		v := *preferredAssistant
		s.waitlist[wallet] = &v
	} else if _, exists := s.waitlist[wallet]; !exists {
		s.waitlist[wallet] = nil
	}
	prevEmail := s.waitlistEmails[wallet]
	effective := ""
	if suppliedEmail != nil {
		effective = *suppliedEmail
	} else if appEmail := s.appEmails[wallet]; appEmail != "" {
		effective = appEmail
	}
	if prevEmail == "" && effective != "" {
		s.waitlistEmails[wallet] = effective
	}
	savedEmail := s.waitlistEmails[wallet]
	admitted := s.admitted[wallet] && !s.revoked[wallet]
	return AgentBetaWaitlistJoinResult{
		Record: AgentBetaRecord{
			Admitted:           admitted,
			Waitlisted:         true,
			HasEmail:           savedEmail != "",
			PreferredAssistant: s.waitlist[wallet],
		},
		WaitlistID:   "wl-" + wallet[:8],
		Email:        savedEmail,
		ShouldNotify: savedEmail != "" && !admitted && prevEmail == "",
	}, nil
}

type fakeEmailSender struct {
	mu   sync.Mutex
	sent []email.Message
	err  error
}

func (f *fakeEmailSender) Send(_ context.Context, msg email.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, msg)
	return f.err
}

func testAgentBetaHandlerWithEmail(t *testing.T, store AgentBetaStore, mode AgentBetaGateMode, sender email.Sender, wallet, settings solana.PublicKey) (http.Handler, string) {
	t.Helper()
	r := chi.NewRouter()
	api := humachi.New(r, apiConfig())
	routes := newAgentBetaRoutes(nil, AgentBeta{Store: store, GateMode: mode, Email: sender, AppURL: "https://app.askloyal.com"})
	routes.principal = func(_ context.Context, in SessionInput) (Principal, error) {
		if in.Cookie == "" {
			return Principal{}, refuse(Unauthenticated, nil)
		}
		return Principal{Wallet: wallet, Settings: settings, SmartAccount: settings}, nil
	}
	routes.register(api)
	return r, walletSessionCookie + "=test-session"
}

func testAgentBetaHandler(t *testing.T, store AgentBetaStore, mode AgentBetaGateMode, wallet, settings solana.PublicKey) (http.Handler, string) {
	return testAgentBetaHandlerWithEmail(t, store, mode, nil, wallet, settings)
}

func TestAgentBetaRedeemExhaustionExpiryAndRevocation(t *testing.T) {
	store := newFakeAgentBetaStore()
	past := time.Now().UTC().Add(-time.Hour)
	now := time.Now().UTC()
	store.addCode("LOY123", 1, nil, nil)
	store.addCode("BATCH2", 2, nil, nil)
	store.addCode("OLD999", 5, &past, nil)
	store.addCode("OFF999", 5, nil, &now)

	walletA := solana.NewWallet().PublicKey()
	walletB := solana.NewWallet().PublicKey()
	walletC := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()

	handlerA, cookieA := testAgentBetaHandler(t, store, AgentBetaInviteOnly, walletA, settings)

	// Unadmitted status check
	req := httptest.NewRequest(http.MethodGet, agentBetaStatusPath, nil)
	req.Header.Set("Cookie", cookieA)
	rec := httptest.NewRecorder()
	handlerA.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var status AgentBetaStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Admitted || status.GateMode != AgentBetaInviteOnly {
		t.Fatalf("unexpected initial status: %+v", status)
	}

	// Gate rejects unadmitted wallet
	gate := &AgentBeta{Store: store, GateMode: AgentBetaInviteOnly}
	if err := gate.RequireAccess(context.Background(), walletA.String()); err == nil {
		t.Fatal("expected gate refusal for unadmitted wallet")
	}

	// Expired code rejected 409
	req = httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"old999"}`))
	req.Header.Set("Cookie", cookieA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handlerA.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expired code want 409, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Disabled code rejected 409
	req = httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"OFF999"}`))
	req.Header.Set("Cookie", cookieA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handlerA.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("disabled code want 409, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Valid 1-use code admits wallet A (case-insensitive normalization)
	req = httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":" loy123 "}`))
	req.Header.Set("Cookie", cookieA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handlerA.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid redeem want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if err := gate.RequireAccess(context.Background(), walletA.String()); err != nil {
		t.Fatalf("expected admitted wallet to pass gate, got %v", err)
	}

	// Same 1-use code rejected for wallet B
	handlerB, cookieB := testAgentBetaHandler(t, store, AgentBetaInviteOnly, walletB, settings)
	req = httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"LOY123"}`))
	req.Header.Set("Cookie", cookieB)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handlerB.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("exhausted 1-use code want 409, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Concurrent race on 2-use code: walletB + walletC succeed; fourth wallet fails
	handlerC, cookieC := testAgentBetaHandler(t, store, AgentBetaInviteOnly, walletC, settings)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for idx, tc := range []struct {
		h http.Handler
		c string
	}{{handlerB, cookieB}, {handlerC, cookieC}} {
		wg.Add(1)
		go func(i int, h http.Handler, c string) {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"BATCH2"}`))
			r.Header.Set("Cookie", c)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			codes[i] = w.Code
		}(idx, tc.h, tc.c)
	}
	wg.Wait()
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("batch 2-use codes want [200 200], got %v", codes)
	}

	// Revocation immediately blocks gate and prevents re-redeeming
	store.mu.Lock()
	store.revoked[walletA.String()] = true
	store.mu.Unlock()
	if err := gate.RequireAccess(context.Background(), walletA.String()); err == nil {
		t.Fatal("expected revoked wallet to fail gate")
	}
	req = httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"LOY123"}`))
	req.Header.Set("Cookie", cookieA)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handlerA.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("revoked redeem want 403, got %d", rec.Code)
	}
}

func TestAgentBetaRateLimitWaitlistAndOpenMode(t *testing.T) {
	store := newFakeAgentBetaStore()
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	handler, cookie := testAgentBetaHandler(t, store, AgentBetaInviteOnly, wallet, settings)

	// Waitlist joins cleanly
	req := httptest.NewRequest(http.MethodPost, agentBetaWaitlistPath, bytes.NewBufferString(`{"preferredAssistant":"chatgpt"}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("waitlist want 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Rate limit kicks in after 10 attempts
	for i := 0; i < inviteMaxAttempts; i++ {
		r := httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"BAD000"}`))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d want 400, got %d", i+1, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, agentBetaRedeemPath, bytes.NewBufferString(`{"code":"BAD000"}`))
	r.Header.Set("Cookie", cookie)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 11 want 429, got %d", w.Code)
	}

	// Open GA mode bypasses invite requirement
	openGate := &AgentBeta{Store: store, GateMode: AgentBetaOpen}
	if err := openGate.RequireAccess(context.Background(), wallet.String()); err != nil {
		t.Fatalf("open mode should allow all wallets, got %v", err)
	}
	openHandler, openCookie := testAgentBetaHandler(t, store, AgentBetaOpen, wallet, settings)
	req = httptest.NewRequest(http.MethodGet, agentBetaStatusPath, nil)
	req.Header.Set("Cookie", openCookie)
	rec = httptest.NewRecorder()
	openHandler.ServeHTTP(rec, req)
	var status AgentBetaStatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &status)
	if !status.Admitted || status.GateMode != AgentBetaOpen {
		t.Fatalf("open mode status mismatch: %+v", status)
	}
}

func TestAgentBetaWaitlistEmailDeliveryValidationAndDedup(t *testing.T) {
	store := newFakeAgentBetaStore()
	sender := &fakeEmailSender{}
	wallet := solana.NewWallet().PublicKey()
	settings := solana.NewWallet().PublicKey()
	handler, cookie := testAgentBetaHandlerWithEmail(t, store, AgentBetaInviteOnly, sender, wallet, settings)

	// Invalid email is rejected with 400 and sends no email
	req := httptest.NewRequest(http.MethodPost, agentBetaWaitlistPath, bytes.NewBufferString(`{"preferredAssistant":"claude","email":"not-an-email"}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid email want 400, got %d (%s)", rec.Code, rec.Body.String())
	}
	if len(sender.sent) != 0 {
		t.Fatalf("expected 0 emails on invalid input, got %d", len(sender.sent))
	}

	// First join with valid email saves and sends one confirmation email
	req = httptest.NewRequest(http.MethodPost, agentBetaWaitlistPath, bytes.NewBufferString(`{"preferredAssistant":"claude","email":"Alice@Example.com"}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid waitlist join want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var status AgentBetaStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode waitlist status: %v", err)
	}
	if !status.Waitlisted || !status.HasEmail {
		t.Fatalf("expected waitlisted=true hasEmail=true, got %+v", status)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected 1 confirmation email, got %d", len(sender.sent))
	}
	if sender.sent[0].To != "alice@example.com" || !strings.Contains(sender.sent[0].Text, "Claude") {
		t.Fatalf("unexpected confirmation email: %+v", sender.sent[0])
	}

	// Re-submitting (even with a different email) does NOT send another email or overwrite email
	req = httptest.NewRequest(http.MethodPost, agentBetaWaitlistPath, bytes.NewBufferString(`{"preferredAssistant":"chatgpt","email":"victim@example.com"}`))
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat waitlist join want 200, got %d", rec.Code)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("expected still 1 email after repeat submit, got %d", len(sender.sent))
	}
	if store.waitlistEmails[wallet.String()] != "alice@example.com" {
		t.Fatalf("expected original email preserved, got %q", store.waitlistEmails[wallet.String()])
	}

	// Email delivery failure is best-effort and does not fail waitlist signup
	wallet2 := solana.NewWallet().PublicKey()
	failingSender := &fakeEmailSender{err: errors.New("resend down")}
	handler2, cookie2 := testAgentBetaHandlerWithEmail(t, store, AgentBetaInviteOnly, failingSender, wallet2, settings)
	req = httptest.NewRequest(http.MethodPost, agentBetaWaitlistPath, bytes.NewBufferString(`{"preferredAssistant":"grok","email":"bob@example.com"}`))
	req.Header.Set("Cookie", cookie2)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("waitlist join when email fails want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if len(failingSender.sent) != 1 {
		t.Fatalf("expected email attempt recorded, got %d", len(failingSender.sent))
	}
}
