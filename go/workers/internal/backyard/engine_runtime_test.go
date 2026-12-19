package backyard

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
)

// restartJournalFixture is the reviewable signed-unsent restart journal kept in
// go/workers/testdata/backyard. It models the persisted state a crashed process
// hands to its successor: an immutable signed wire whose send may or may not
// have landed, plus both owner dialects accepted during the cutover.
type restartJournalFixture struct {
	Schema      string `json:"schema"`
	RouteKey    string `json:"routeKey"`
	LeaseOwner  string `json:"leaseOwner"`
	LegacyOwner string `json:"legacyOwner"`
	Operation   struct {
		OperationID             string `json:"operationId"`
		Status                  string `json:"status"`
		Action                  string `json:"action"`
		StrategyKey             string `json:"strategyKey"`
		IdempotencyKey          string `json:"idempotencyKey"`
		SignedWireBase64        string `json:"signedWireBase64"`
		SignedWireSHA256        string `json:"signedWireSha256"`
		TransactionSignature    string `json:"transactionSignature"`
		RecentBlockhash         string `json:"recentBlockhash"`
		LastValidBlockHeight    int64  `json:"lastValidBlockHeight"`
		BroadcastIntentRecorded bool   `json:"broadcastIntentRecorded"`
	} `json:"operation"`
}

func loadRestartJournal(t *testing.T) restartJournalFixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "backyard", "signed_unsent_restart_operation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal restartJournalFixture
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatal(err)
	}
	wire, err := base64.StdEncoding.DecodeString(journal.Operation.SignedWireBase64)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(wire)
	if hex.EncodeToString(digest[:]) != journal.Operation.SignedWireSHA256 {
		t.Fatalf("restart journal wire hash is incoherent: %s", journal.Operation.SignedWireSHA256)
	}
	if journal.RouteKey != productionRouteKey {
		t.Fatalf("restart journal left the fixed production route: %s", journal.RouteKey)
	}
	return journal
}

func journalOperation(journal restartJournalFixture, status OperationStatus) PersistedOperation {
	return PersistedOperation{
		Operation: Operation{ID: journal.Operation.OperationID, RouteKey: journal.RouteKey},
		Status:    status,
	}
}

// runtimeEvents records engine boundary crossings so tests can assert
// financial ordering, such as recovery strictly preceding fresh decisions.
type runtimeEvents struct {
	mu     sync.Mutex
	events []string
}

func (e *runtimeEvents) add(event string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, event)
}

func (e *runtimeEvents) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.events...)
}

func TestRestartJournalRecoveryPrecedesFreshDecisions(t *testing.T) {
	journal := loadRestartJournal(t)
	manifest := readyWorkerManifest(t)

	// Phase 1: the restarted process finds the signed operation and its send is
	// ambiguous. The ambiguous send must stop the tick without observing or
	// journaling any fresh decision.
	ambiguous := &runtimeEvents{}
	phase1 := &Worker{routeKey: journal.RouteKey, interval: time.Millisecond, manifest: manifest, runtime: tickRuntime{
		loadNonterminal: func(context.Context, string) (*PersistedOperation, error) {
			ambiguous.add("load")
			operation := journalOperation(journal, Signed)
			return &operation, nil
		},
		advance: func(context.Context, PersistedOperation) error {
			ambiguous.add("recover-signed")
			return errors.New("ambiguous send after durable broadcast intent: connection reset")
		},
		observe: func(context.Context) (Observation, error) {
			ambiguous.add("observe")
			return Observation{}, nil
		},
		recordDecision: func(context.Context, string, Observation, Decision, string, *releaseRequest) (DecisionRecord, error) {
			ambiguous.add("journal")
			return DecisionRecord{}, nil
		},
	}}
	err := phase1.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ambiguous send after durable broadcast intent") {
		t.Fatalf("ambiguous signed send did not stop the tick: %v", err)
	}
	if got := strings.Join(ambiguous.snapshot(), ","); got != "load,recover-signed" {
		t.Fatalf("restart with ambiguous send touched fresh decisions: %v", got)
	}

	// Phase 2: the next restart finds the same operation with its durable
	// broadcast intent. Recovery advances it, the journal clears, and only then
	// is a fresh observation permitted on the following tick.
	recovered := &runtimeEvents{}
	loads := 0
	phase2 := &Worker{routeKey: journal.RouteKey, interval: time.Millisecond, manifest: manifest, runtime: tickRuntime{
		loadNonterminal: func(context.Context, string) (*PersistedOperation, error) {
			loads++
			recovered.add("load")
			if loads == 1 {
				operation := journalOperation(journal, BroadcastIntent)
				return &operation, nil
			}
			return nil, nil
		},
		advance: func(context.Context, PersistedOperation) error {
			recovered.add("recover-intent")
			return nil
		},
		observe: func(context.Context) (Observation, error) {
			recovered.add("observe")
			return tickObservation(Snapshot{ObservationID: "post-recovery", Slot: 11, RouteKind: RouteKind, Fresh: true}), nil
		},
		recordDecision: func(_ context.Context, _ string, _ Observation, decision Decision, _ string, _ *releaseRequest) (DecisionRecord, error) {
			t.Fatalf("post-recovery hold wrote a journal row: %+v", decision)
			return DecisionRecord{}, nil
		},
	}}
	if err := phase2.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := phase2.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(recovered.snapshot(), ","); got != "load,recover-intent,load,observe" {
		t.Fatalf("fresh decision preceded or replaced intent recovery: %s", got)
	}
}

func TestNewEngineFailsClosedWithoutInjectedDependencies(t *testing.T) {
	commit := strings.Repeat("a", 40)
	validOwner := "worker:backyard:backyard-eu-1:sha-" + commit
	unpinned := ed25519.NewKeyFromSeed([]byte(bytes32(1)))
	base := EngineConfig{
		Vault:       rwa.Name,
		Database:    &Database{pool: &pgxpool.Pool{}, vault: rwa},
		RPC:         &chain.Client{},
		View:        &View{vault: rwa},
		Credentials: Credentials{key: unpinned, delegate: testBackyardDelegatePub},
		Config:      DefaultConfig(),
		Owner:       validOwner,
	}
	// A complete injected runtime still requires the production-pinned
	// delegated executor capability; an offline test cannot own one, so the
	// only constructible EngineConfig is one that fails the capability pin.
	if _, err := NewEngine(base); err == nil || !strings.Contains(err.Error(), "pinned delegated executor") {
		t.Fatalf("injected runtime accepted an unpinned signing capability: %v", err)
	}
	// Each mutation names the check that must reject it, so no case passes
	// merely because the offline capability is unpinned.
	for name, tc := range map[string]struct {
		mutate func(*EngineConfig)
		want   string
	}{
		"missing vault":        {func(c *EngineConfig) { c.Vault = "" }, "no Backyard vault"},
		"unknown vault":        {func(c *EngineConfig) { c.Vault = "both" }, "no Backyard vault"},
		"other database":       {func(c *EngineConfig) { c.Database = &Database{vault: looping} }, "database must own vault"},
		"other view":           {func(c *EngineConfig) { c.View = &View{vault: looping} }, "view must observe vault"},
		"missing database":     {func(c *EngineConfig) { c.Database = nil }, ""},
		"missing rpc":          {func(c *EngineConfig) { c.RPC = nil }, ""},
		"missing view":         {func(c *EngineConfig) { c.View = nil }, ""},
		"missing credentials":  {func(c *EngineConfig) { c.Credentials = Credentials{} }, ""},
		"truncated capability": {func(c *EngineConfig) { c.Credentials = Credentials{key: unpinned[:ed25519.SeedSize]} }, ""},
		"unknown selector":     {func(c *EngineConfig) { c.Selector = "both" }, "unknown Backyard selector mode"},
		"missing owner":        {func(c *EngineConfig) { c.Owner = "" }, "instance identity"},
		"invalid poll config":  {func(c *EngineConfig) { c.Config = Config{PollInterval: 0} }, ""},
	} {
		config := base
		tc.mutate(&config)
		_, err := NewEngine(config)
		if err == nil || tc.want != "" && !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s did not fail closed on its own check: %v", name, err)
		}
	}
	if _, err := NewEngine(EngineConfig{}); err == nil {
		t.Fatal("NewEngine accepted an uninjected runtime")
	}
}

func bytes32(value byte) []byte {
	return append([]byte(nil), repeat(value, 32)...)
}

func repeat(value byte, count int) []byte {
	out := make([]byte, count)
	for index := range out {
		out[index] = value
	}
	return out
}
