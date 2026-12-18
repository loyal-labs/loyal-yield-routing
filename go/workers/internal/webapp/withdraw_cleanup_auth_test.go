package webapp

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
)

func TestEarnAccountHandlersPreserveAuthRefusalStatus(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nobody:nothing@127.0.0.1:1/none")
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()
	rpc, err := chain.New("http://127.0.0.1:1", time.Second)
	if err != nil {
		t.Fatalf("chain.New: %v", err)
	}
	auth, err := NewAuth("secret-for-the-test-only", "", pool, rpc)
	if err != nil {
		t.Fatalf("NewAuth: %v", err)
	}
	routes := earnRoutes{auth: auth}

	cases := []struct {
		name string
		call func() error
	}{
		{
			name: "earnCleanupPrepare",
			call: func() error {
				_, err := routes.earnCleanupPrepare(context.Background(), &earnCleanupPrepareInput{})
				return err
			},
		},
		{
			name: "earnCleanupConfirm",
			call: func() error {
				_, err := routes.earnCleanupConfirm(context.Background(), &earnCleanupConfirmInput{})
				return err
			},
		},
		{
			name: "earnPoliciesPrepare",
			call: func() error {
				_, err := routes.earnPoliciesPrepare(context.Background(), &earnPoliciesPrepareInput{})
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			var refused *routeError
			if !errors.As(err, &refused) {
				t.Fatalf("expected *routeError, got %T (%v)", err, err)
			}
			if refused.GetStatus() != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d (code=%q)", refused.GetStatus(), http.StatusUnauthorized, refused.Detail.Code)
			}
			if refused.Detail.Code != "unauthenticated" {
				t.Fatalf("code = %q, want %q", refused.Detail.Code, "unauthenticated")
			}
		})
	}
}
