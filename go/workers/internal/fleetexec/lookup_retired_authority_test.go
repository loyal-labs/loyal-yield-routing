package fleetexec

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/prometheus/client_golang/prometheus"
	sdk "github.com/solana-foundation/solana-go/v2"
)

func TestRetiredLookupAuthorityGuards(t *testing.T) {
	fresh := "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV"
	if !isRetiredLookupAuthority(retiredLookupAuthority62JLk) {
		t.Fatal("62JLk must be treated as retired compromised lookup authority")
	}
	if !isRetiredLookupAuthority(retiredLookupAuthorityBAqg) {
		t.Fatal("BAqg must be treated as retired compromised lookup authority")
	}
	if isRetiredLookupAuthority(fresh) {
		t.Fatal("fresh authority must not be treated as retired")
	}

	// Complete frozen/retired shared_market shard remains compatible read-only
	// when no new addresses need to be extended, and keeps its physical authority
	// without triggering false drift after family authority rotates.
	complete := []lookupCatalogPhysical{{
		id:        1,
		authority: retiredLookupAuthority62JLk,
		frozen:    true,
		shard:     0,
		confirmed: []string{"a", "b"},
	}}
	if got := expectedLookupShardAuthority(complete[0], fresh); got != retiredLookupAuthority62JLk {
		t.Fatalf("expectedLookupShardAuthority(frozen) = %q, want %q", got, retiredLookupAuthority62JLk)
	}
	nonFrozen := lookupCatalogPhysical{id: 2, authority: retiredLookupAuthority62JLk, frozen: false}
	if got := expectedLookupShardAuthority(nonFrozen, fresh); got != fresh {
		t.Fatalf("expectedLookupShardAuthority(non-frozen) = %q, want %q", got, fresh)
	}
	if !lookupCatalogCompatible(complete, 1, [][]string{{"a", "b"}}, fresh) {
		t.Fatal("complete frozen retired shard should stay readable without unnecessary rollover")
	}
	// When new addresses must be appended, frozen/retired shard must NOT be extended
	// in place — compatibility returns false so catalog rolls over under fresh authority.
	if lookupCatalogCompatible(complete, 1, [][]string{{"a", "b", "c"}}, fresh) {
		t.Fatal("frozen retired shard with missing suffix must trigger rollover instead of extend")
	}

	// Cleanup and catalog planning fail closed on retired authorities without touching DB.
	var store Store
	for _, retired := range []string{retiredLookupAuthority62JLk, retiredLookupAuthorityBAqg} {
		_, err := store.queueLookupCleanup(context.Background(), lookupCleanupCandidate{
			intent: LookupIntent{
				Kind:         LookupDeactivate,
				TableAddress: "Table11111111111111111111111111111111111111",
				Authority:    retired,
				Payer:        retired,
			},
		}, LookupSnapshot{
			Slot:             100,
			Address:          "Table11111111111111111111111111111111111111",
			Owner:            lookupProgram,
			Authority:        retired,
			DeactivationSlot: math.MaxUint64,
		})
		if !errors.Is(err, errRetiredLookupAuthority) {
			t.Fatalf("queueLookupCleanup(%s) error = %v, want errRetiredLookupAuthority", retired, err)
		}

		_, _, err = store.planLookupCatalog(context.Background(), lookupCatalog{
			authority: retired,
			payer:     retired,
			capacity:  20,
			addresses: []string{"a"},
		}, lookupPlanningBank{slot: 100, authority: retired})
		if !errors.Is(err, errRetiredLookupAuthority) {
			t.Fatalf("planLookupCatalog(%s) error = %v, want errRetiredLookupAuthority", retired, err)
		}
	}
}

func TestLookupWorkerNeverRebroadcastsFrozenSubmittedExtendOp(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{77}, 32))
	authority := sdk.PublicKeyFromBytes(key.Public().(ed25519.PublicKey)).String()
	table, err := lookupDerivedAddress(authority, 100)
	if err != nil {
		t.Fatal(err)
	}
	intent := LookupIntent{
		Cluster:       "mainnet-beta",
		OperationID:   99,
		FamilyID:      1,
		TableID:       7,
		Kind:          LookupExtend,
		TableAddress:  table,
		Authority:     authority,
		Payer:         authority,
		MutationEpoch: 1,
		Prefix:        []string{sdk.SystemProgramID.String()},
		Extension:     []string{sdk.TokenProgramID.String()},
	}
	wire, err := signLookupMutation(intent, sdk.Hash([32]byte{9}).String(), 1150, key)
	if err != nil {
		t.Fatal(err)
	}

	var sendCalls atomic.Int32
	var statusCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "sendTransaction":
			sendCalls.Add(1)
			t.Errorf("frozen submitted extend op MUST NOT call sendTransaction")
			http.Error(w, "forbidden send", http.StatusInternalServerError)
		case "getSignatureStatuses":
			statusCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": 1200},
					"value":   []any{nil},
				},
			})
		case "getEpochInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"absoluteSlot": uint64(1200),
					"blockHeight":  uint64(1100), // not yet expired -> Observe returns Kind=0
					"epoch":        uint64(1),
					"slotIndex":    uint64(1),
					"slotsInEpoch": uint64(432000),
				},
			})
		case "getBlockHeight":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  uint64(1100),
			})
		default:
			t.Errorf("unexpected rpc method %q", req.Method)
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	client, err := chain.New(srv.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	w := &LookupWorker{
		store: &Store{},
		chain: client,
		config: LookupWorkerConfig{
			Cluster:      "mainnet-beta",
			Owner:        "test-worker",
			TickDeadline: 5 * time.Second,
			Facts:        engine.NewFacts(prometheus.NewRegistry()),
		},
	}
	op := LookupOperation{
		Intent:      intent,
		State:       "submitted",
		TableFrozen: true,
	}
	attempt := LookupAttempt{Intent: intent, Wire: wire}

	// w.land takes the observation-only branch (chain.Observe) without ever calling
	// chain.Land / sendTransaction; then deferLookupRecovery hits nil pool and panics
	// only if we call it, so verify the observation-only decision directly AND with
	// a panic guard proving zero sendTransaction calls occurred before DB defer.
	func() {
		defer func() { _ = recover() }()
		_ = w.land(context.Background(), op, attempt)
	}()
	if sendCalls.Load() != 0 {
		t.Fatalf("sendTransaction called %d times for frozen submitted extend op, want 0", sendCalls.Load())
	}
	if statusCalls.Load() == 0 {
		t.Fatal("expected observation-only getSignatureStatuses call for frozen submitted extend op")
	}
}

func TestLookupUnchangedCloseRequiresExpectedDeactivationSlot(t *testing.T) {
	table := "Table11111111111111111111111111111111111111"
	intent := LookupIntent{
		Kind:         LookupClose,
		TableAddress: table,
		Authority:    retiredLookupAuthority62JLk,
		Payer:        retiredLookupAuthority62JLk,
		Prefix:       []string{sdk.SystemProgramID.String()},
	}
	snapshot := LookupSnapshot{
		Address:          table,
		Owner:            lookupProgram,
		Slot:             2000,
		Authority:        retiredLookupAuthority62JLk,
		Addresses:        []string{sdk.SystemProgramID.String()},
		DeactivationSlot: 1002,
	}
	if lookupUnchanged(intent, snapshot) {
		t.Fatal("close intent without ExpectedDeactivationSlot must not match unchanged")
	}
	slot := uint64(1002)
	intent.ExpectedDeactivationSlot = &slot
	if !lookupUnchanged(intent, snapshot) {
		t.Fatal("close intent with matching ExpectedDeactivationSlot must match unchanged")
	}
	other := uint64(1003)
	intent.ExpectedDeactivationSlot = &other
	if lookupUnchanged(intent, snapshot) {
		t.Fatal("close intent with mismatched ExpectedDeactivationSlot must not match unchanged")
	}
}
