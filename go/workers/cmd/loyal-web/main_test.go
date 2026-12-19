package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
)

func TestGrantChecksFinishWithinOneBoundWhenTheDatabaseNeverAnswers(t *testing.T) {
	blackhole, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blackhole.Close()
	pool, err := pgxpool.New(t.Context(), fmt.Sprintf("postgres://u:p@%s/db?sslmode=disable", blackhole.Addr()))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	oldBound := grantBound
	grantBound = 300 * time.Millisecond
	t.Cleanup(func() { grantBound = oldBound })
	start := time.Now()
	verdicts := checkGrants(t.Context(), pool, pool)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the grant checks took %s against a database that never answers, want about %s", took.Round(time.Second), grantBound)
	}
	if verdicts != (grantVerdicts{}) {
		t.Fatalf("a check that timed out must degrade its routes: %+v", verdicts)
	}
}

func TestWebHandlerRecoversRoutesAfterTransientStartupGrantFailure(t *testing.T) {
	oldInit, oldCap := grantRecoveryInitial, grantRecoveryCap
	grantRecoveryInitial = 5 * time.Millisecond
	grantRecoveryCap = 10 * time.Millisecond
	t.Cleanup(func() {
		grantRecoveryInitial = oldInit
		grantRecoveryCap = oldCap
	})

	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "Vercel")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	upstreamURL, _ := url.Parse(upstream.URL)

	baseCfg := webapp.Config{
		Upstream: upstreamURL,
		Dist:     fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	}
	initialStates := grantStates{Stats: webapp.GrantError}
	_, initialHandler := assembleWebHandler(baseCfg, nil, pool, nil, initialStates.verdicts(), nil)
	handler := &swapHandler{}
	handler.store(initialHandler)

	// Before recovery, /api/earn/stats falls through to upstream.
	before := httptest.NewRecorder()
	handler.ServeHTTP(before, httptest.NewRequest(http.MethodGet, "/api/earn/stats", nil))
	if before.Code != http.StatusServiceUnavailable || before.Header().Get("X-Loyal-API-Source") != "" {
		t.Fatalf("before recovery: status=%d source=%q, want 503 proxied without X-Loyal-API-Source", before.Code, before.Header().Get("X-Loyal-API-Source"))
	}

	var probeAttempt atomic.Int32
	var swaps atomic.Int32
	recoverGrants(
		t.Context(),
		initialStates,
		nil,
		func(ctx context.Context, s *grantStates) (bool, int) {
			return probePendingGrantStates(ctx, pool, nil, s, func(_ context.Context, _ *pgxpool.Pool, _ string, _ []webapp.Grant) webapp.GrantStatus {
				if probeAttempt.Add(1) == 1 {
					return webapp.GrantError
				}
				return webapp.GrantHeld
			})
		},
		nil,
		func(grants grantVerdicts, earnGrants map[string]bool) {
			swaps.Add(1)
			_, next := assembleWebHandler(baseCfg, nil, pool, nil, grants, earnGrants)
			handler.store(next)
		},
	)
	if got := swaps.Load(); got != 1 {
		t.Fatalf("handler swaps = %d, want 1", got)
	}

	// After recovery, Go serves /api/earn/stats instead of proxying to upstream.
	after := httptest.NewRecorder()
	handler.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/api/earn/stats", nil))
	if after.Header().Get("X-Loyal-API-Source") != "go" {
		t.Fatalf("after recovery: X-Loyal-API-Source=%q (status=%d), want go", after.Header().Get("X-Loyal-API-Source"), after.Code)
	}
}

func TestWebRecoveryStopsWithoutSwappingWhenGrantsAreDenied(t *testing.T) {
	oldInit, oldCap := grantRecoveryInitial, grantRecoveryCap
	grantRecoveryInitial = 5 * time.Millisecond
	grantRecoveryCap = 10 * time.Millisecond
	t.Cleanup(func() {
		grantRecoveryInitial = oldInit
		grantRecoveryCap = oldCap
	})

	pool, err := pgxpool.New(t.Context(), "postgres://u:p@127.0.0.1:1/db?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var swaps atomic.Int32
	recoverGrants(
		t.Context(),
		grantStates{Stats: webapp.GrantError},
		nil,
		func(ctx context.Context, s *grantStates) (bool, int) {
			return probePendingGrantStates(ctx, pool, nil, s, func(_ context.Context, _ *pgxpool.Pool, _ string, _ []webapp.Grant) webapp.GrantStatus {
				return webapp.GrantDenied
			})
		},
		nil,
		func(grantVerdicts, map[string]bool) {
			swaps.Add(1)
		},
	)
	if got := swaps.Load(); got != 0 {
		t.Fatalf("handler swaps on GrantDenied = %d, want 0", got)
	}
}

func TestAMalformedYieldDatabaseURLStillServesEarnMaxWithoutAPY(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "WEB_YIELD_DATABASE_URL"), []byte("not a url"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	rpcClient, err := chain.New("http://127.0.0.1:1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	yieldDB := openDB(t.Context(), "Earn MAX routes", "WEB_YIELD_DATABASE_URL")
	max := earnMax(rpcClient, grantVerdicts{EarnMax: true}, yieldDB)
	if max == nil {
		t.Fatal("a malformed yield database URL only costs APY; Earn MAX must still be served")
	}
	if max.Consents != nil || max.Attempts != nil || max.WithdrawalStatus != nil {
		t.Fatal("unavailable withdrawal storage must leave approval and claim accounting capabilities absent")
	}
}

func TestEarnRelayKeepsTheRPCURLsWhenTheAPIKeyIsSet(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{
		"WEB_EVM_RPC_URLS": "base=https://rpc.example/base",
		"RELAY_API_KEY":    " k \n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	t.Setenv("LOYAL_WEB_SOLANA_CLUSTER", "mainnet")
	rpcClient, err := chain.New("http://127.0.0.1:1", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	relay := earn(t.Context(), prometheus.NewRegistry(), rpcClient, nil, nil, nil).Relay
	if relay.APIKey != "k" || relay.EVMRPC["base"] != "https://rpc.example/base" {
		t.Fatalf("Relay APIKey=%q EVMRPC=%v, want the key and the base RPC", relay.APIKey, relay.EVMRPC)
	}
}

func TestCompromisedRouterPublicKeyMarksEarnCompromised(t *testing.T) {
	for _, key := range []string{
		"62JLkPeE4oG65LRB3W3m52RVicmYq3xFHdv7TecCsPj5",
		"BAqgbERmvUViqDSx961xpRBHGt68SpACiWL4t9696qZZ",
	} {
		t.Run(key[:4], func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "EARN_YIELD_ROUTER_PUBLIC_KEY"), []byte(key), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CREDENTIALS_DIRECTORY", dir)
			t.Setenv("LOYAL_WEB_SOLANA_CLUSTER", "mainnet")
			got := newEarnTemplate(webapp.NewSponsorRefusals(prometheus.NewRegistry()), nil, nil)
			if got == nil {
				t.Fatal("expected non-nil Earn template")
			}
			if !got.CompromisedPolicySigner {
				t.Fatalf("expected CompromisedPolicySigner=true for %s", key)
			}
			if !got.PolicySigner.IsZero() {
				t.Fatalf("expected PolicySigner to remain zero for %s, got %s", key, got.PolicySigner)
			}
		})
	}
}
