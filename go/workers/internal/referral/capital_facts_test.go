package referral

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
)

func fastReferralRetry(t *testing.T) {
	t.Helper()
	prevBase, prevMax := referralRPCRetryBase, referralRPCRetryMax
	referralRPCRetryBase = time.Millisecond
	referralRPCRetryMax = 4 * time.Millisecond
	t.Cleanup(func() {
		referralRPCRetryBase = prevBase
		referralRPCRetryMax = prevMax
	})
}

func encodeClockAccount(slot uint64, unix int64) map[string]any {
	data := make([]byte, 40)
	binary.LittleEndian.PutUint64(data[0:8], slot)
	binary.LittleEndian.PutUint64(data[32:40], uint64(unix))
	return map[string]any{
		"data":       []string{base64.StdEncoding.EncodeToString(data), "base64"},
		"executable": false,
		"lamports":   1,
		"owner":      solana.SysVarPubkey.String(),
	}
}

func TestReadCapitalFactsRetriesTransientRPCBehind(t *testing.T) {
	fastReferralRetry(t)

	var firstAvailCalls, historyCalls int
	var gotMinContextSlot uint64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		switch req.Method {
		case "getFirstAvailableBlock":
			firstAvailCalls++
			if firstAvailCalls == 1 {
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32429, "message": "rate limited"},
				})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": 1})
		case "getSignaturesForAddress":
			historyCalls++
			var opts struct {
				MinContextSlot uint64 `json:"minContextSlot"`
			}
			if len(req.Params) > 1 {
				_ = json.Unmarshal(req.Params[1], &opts)
			}
			gotMinContextSlot = opts.MinContextSlot
			if historyCalls <= 2 {
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32016, "message": "Min context slot not reached"},
				})
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": []any{}})
		default:
			t.Fatalf("unexpected RPC method %s", req.Method)
		}
	}))
	defer server.Close()

	c, err := chain.New(server.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	facts, gap, err := readCapitalFacts(context.Background(), c, earnmax.Authority{}, solana.PublicKey{1}, []solana.PublicKey{{2}}, 100, 200, time.Unix(1000, 0).UTC())
	if err != nil || gap != "" || len(facts) != 0 {
		t.Fatalf("readCapitalFacts = (facts=%d, gap=%q, err=%v), want empty clean result", len(facts), gap, err)
	}
	if firstAvailCalls != 2 || historyCalls != 3 || gotMinContextSlot != 200 {
		t.Fatalf("calls=(firstAvail=%d, history=%d) minContextSlot=%d, want (2, 3) and 200", firstAvailCalls, historyCalls, gotMinContextSlot)
	}
}

func TestReadCapitalFactsFailsFastOnNonRetryableAndBoundsBehindRetries(t *testing.T) {
	fastReferralRetry(t)

	t.Run("persistent ErrBehind exhausts bounded retries", func(t *testing.T) {
		var historyCalls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			switch req.Method {
			case "getFirstAvailableBlock":
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": 1})
			case "getSignaturesForAddress":
				historyCalls++
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32016, "message": "Min context slot not reached"},
				})
			default:
				t.Fatalf("unexpected RPC method %s", req.Method)
			}
		}))
		defer server.Close()
		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = readCapitalFacts(context.Background(), c, earnmax.Authority{}, solana.PublicKey{1}, []solana.PublicKey{{2}}, 100, 200, time.Unix(1000, 0).UTC())
		if !errors.Is(err, chain.ErrBehind) {
			t.Fatalf("err = %v, want chain.ErrBehind", err)
		}
		if historyCalls != 4 {
			t.Fatalf("historyCalls = %d, want 4 (1ms, 2ms, 4ms backoff + final attempt)", historyCalls)
		}
	})

	t.Run("non-retryable RPC error fails on first attempt", func(t *testing.T) {
		var historyCalls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			switch req.Method {
			case "getFirstAvailableBlock":
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": 1})
			case "getSignaturesForAddress":
				historyCalls++
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32602, "message": "Invalid param"},
				})
			default:
				t.Fatalf("unexpected RPC method %s", req.Method)
			}
		}))
		defer server.Close()
		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = readCapitalFacts(context.Background(), c, earnmax.Authority{}, solana.PublicKey{1}, []solana.PublicKey{{2}}, 100, 200, time.Unix(1000, 0).UTC())
		if err == nil || historyCalls != 1 {
			t.Fatalf("err=%v historyCalls=%d, want immediate error on attempt 1", err, historyCalls)
		}
	})
}

func TestReadCapitalSnapshotRetriesTornClockAndBehind(t *testing.T) {
	fastReferralRetry(t)

	launch := time.Unix(1700000000, 0).UTC()
	bound := time.Unix(1700000100, 0).UTC()

	t.Run("recovers after ErrBehind and torn SysvarClock slot boundary", func(t *testing.T) {
		var calls int
		var gotMinSlot uint64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage   `json:"id"`
				Method string            `json:"method"`
				Params []json.RawMessage `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.Method != "getMultipleAccounts" {
				t.Fatalf("unexpected RPC method %s", req.Method)
			}
			var opts struct {
				MinContextSlot uint64 `json:"minContextSlot"`
			}
			if len(req.Params) > 1 {
				_ = json.Unmarshal(req.Params[1], &opts)
			}
			gotMinSlot = opts.MinContextSlot
			calls++
			switch calls {
			case 1:
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"error": map[string]any{"code": -32016, "message": "Min context slot not reached"},
				})
			case 2:
				// Torn finalized slot boundary: context.slot=478119548, Clock.slot=478119549.
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{
						"context": map[string]any{"slot": 478119548},
						"value":   []any{encodeClockAccount(478119549, bound.Unix()+10)},
					},
				})
			default:
				json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": req.ID,
					"result": map[string]any{
						"context": map[string]any{"slot": 478119549},
						"value":   []any{encodeClockAccount(478119549, bound.Unix()+11)},
					},
				})
			}
		}))
		defer server.Close()

		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := readCapitalSnapshot(context.Background(), c, []solana.PublicKey{solana.SysVarClockPubkey}, 478119500, launch, bound)
		if err != nil {
			t.Fatalf("readCapitalSnapshot: %v", err)
		}
		if calls != 3 || gotMinSlot != 478119500 || snap.slot != 478119549 || snap.at.Unix() != bound.Unix()+11 || len(snap.accounts) != 1 {
			t.Fatalf("unexpected snapshot: calls=%d minSlot=%d snap=%+v", calls, gotMinSlot, snap)
		}
	})

	t.Run("persistent torn SysvarClock still fails closed", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			calls++
			json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": 478119548},
					"value":   []any{encodeClockAccount(478119549, bound.Unix()+10)},
				},
			})
		}))
		defer server.Close()

		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = readCapitalSnapshot(context.Background(), c, []solana.PublicKey{solana.SysVarClockPubkey}, 478119500, launch, bound)
		if !errors.Is(err, errMissingFinalizedClock) || calls != 4 {
			t.Fatalf("err=%v calls=%d, want errMissingFinalizedClock after 4 attempts", err, calls)
		}
	})

	t.Run("clock preceding eligibility fails immediately without retry", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			calls++
			json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": 478119549},
					"value":   []any{encodeClockAccount(478119549, bound.Unix()-1)},
				},
			})
		}))
		defer server.Close()

		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = readCapitalSnapshot(context.Background(), c, []solana.PublicKey{solana.SysVarClockPubkey}, 478119500, launch, bound)
		if err == nil || !strings.Contains(err.Error(), "finalized clock precedes eligibility") || calls != 1 {
			t.Fatalf("err=%v calls=%d, want immediate eligibility error on attempt 1", err, calls)
		}
	})
}
