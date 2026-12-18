package webapp

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
)

func TestDprepAssertWalletCoversReturnsClientRouteErrorOnInsufficientBalance(t *testing.T) {
	ata := solana.PublicKey{9}

	encodeTokenAccount := func(amount uint64) string {
		buf := make([]byte, 165)
		copy(buf[0:32], solana.PublicKey{1}.Bytes())
		copy(buf[32:64], solana.PublicKey{2}.Bytes())
		binary.LittleEndian.PutUint64(buf[64:72], amount)
		buf[108] = 1 // initialized
		return base64.StdEncoding.EncodeToString(buf)
	}

	cases := []struct {
		name    string
		amount  uint64
		rpcBody map[string]any
		wantOK  bool
	}{
		{
			name:   "missing_account_nil",
			amount: 1_000_000,
			rpcBody: map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"context": map[string]any{"slot": 100},
					"value":   []any{nil},
				},
			},
		},
		{
			name:   "rpc_could_not_find_account",
			amount: 1_000_000,
			rpcBody: map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"error": map[string]any{
					"code":    -32602,
					"message": "Invalid param: could not find account",
				},
			},
		},
		{
			name:   "balance_below_requested_max_uint64",
			amount: math.MaxUint64,
			rpcBody: map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"context": map[string]any{"slot": 100},
					"value": []any{
						map[string]any{
							"lamports":   2_039_280,
							"owner":      solana.TokenProgramID.String(),
							"executable": false,
							"rentEpoch":  0,
							"data":       []string{encodeTokenAccount(500_000), "base64"},
						},
					},
				},
			},
		},
		{
			name:   "balance_covers_requested",
			amount: 500_000,
			rpcBody: map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"context": map[string]any{"slot": 100},
					"value": []any{
						map[string]any{
							"lamports":   2_039_280,
							"owner":      solana.TokenProgramID.String(),
							"executable": false,
							"rentEpoch":  0,
							"data":       []string{encodeTokenAccount(500_000), "base64"},
						},
					},
				},
			},
			wantOK: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.rpcBody)
			}))
			defer srv.Close()

			client, err := chain.New(srv.URL, 5*time.Second)
			if err != nil {
				t.Fatalf("chain.New: %v", err)
			}
			routes := dprepRoutes{earnRoutes: earnRoutes{Earn: Earn{Chain: client}}}
			err = routes.assertWalletCovers(context.Background(), ata, tc.amount)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			var refused *routeError
			if !errors.As(err, &refused) {
				t.Fatalf("expected *routeError (4xx refusal that skips slog.Error), got %T (%v)", err, err)
			}
			if refused.GetStatus() != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", refused.GetStatus(), http.StatusBadRequest)
			}
			if refused.Detail.Code != "insufficient_balance" {
				t.Fatalf("code = %q, want %q", refused.Detail.Code, "insufficient_balance")
			}
			if refused.Detail.Message != dprepInsufficientWalletBalance {
				t.Fatalf("message = %q, want %q", refused.Detail.Message, dprepInsufficientWalletBalance)
			}
		})
	}
}
