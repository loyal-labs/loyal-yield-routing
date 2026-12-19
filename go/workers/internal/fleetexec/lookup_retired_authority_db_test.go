package fleetexec

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/prometheus/client_golang/prometheus"
	sdk "github.com/solana-foundation/solana-go/v2"
)

var lookupRetiredPre0154Migrations = []string{
	"0001_loyal_yield_orchestration.sql",
	"0008_route_lookup_tables.sql",
	"0009_idle_vault_routing.sql",
	"0017_reusable_route_lookup_tables.sql",
	"0020_demand_driven_shared_market_catalog.sql",
	"0021_reusable_alt_production_controls.sql",
	"0022_shared_market_alt_bundles.sql",
	"0023_value_priority_rebalance_queue.sql",
	"0024_fleet_route_confirmer.sql",
	"0028_reusable_alt_terminal_repair.sql",
}

func fleetexecLookupTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("FLEETEXEC_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set FLEETEXEC_TEST_DATABASE_URL to a disposable local fleetexec_test database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Host != "127.0.0.1" || !strings.HasPrefix(cfg.ConnConfig.Database, "fleetexec_test") {
		t.Fatal("requires a disposable local fleetexec_test database on 127.0.0.1")
	}
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS loyal_yield CASCADE`); err != nil {
		t.Fatal(err)
	}
	for _, name := range lookupRetiredPre0154Migrations {
		raw, err := os.ReadFile("../../../../migrations/yield/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return pool
}

func applyMigration0154(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	raw, err := os.ReadFile("../../../../migrations/yield/0154_rotate_lookup_table_authority.sql")
	if err != nil {
		t.Fatalf("read 0154: %v", err)
	}
	if _, err := pool.Exec(t.Context(), string(raw)); err != nil {
		t.Fatalf("apply 0154: %v", err)
	}
}

func encodeTestSlotHashes(slots ...uint64) []byte {
	out := make([]byte, 8+40*len(slots))
	binary.LittleEndian.PutUint64(out[:8], uint64(len(slots)))
	for i, s := range slots {
		binary.LittleEndian.PutUint64(out[8+40*i:], s)
		out[8+40*i+8] = byte(i + 1)
	}
	return out
}

func encodeTestALTAccount(authority string, deactivationSlot, lastExtendedSlot uint64, addresses []string) []byte {
	out := make([]byte, 56+32*len(addresses))
	binary.LittleEndian.PutUint32(out[:4], 1) // LookupTable type
	binary.LittleEndian.PutUint64(out[4:12], deactivationSlot)
	binary.LittleEndian.PutUint64(out[12:20], lastExtendedSlot)
	out[20] = 0
	if authority != "" {
		out[21] = 1
		pk := sdk.MustPublicKeyFromBase58(authority)
		copy(out[22:54], pk[:])
	}
	for i, addr := range addresses {
		pk := sdk.MustPublicKeyFromBase58(addr)
		copy(out[56+32*i:56+32*(i+1)], pk[:])
	}
	return out
}

type lookupMockAccount struct {
	owner    string
	lamports uint64
	data     []byte
}

func newLookupMockRPC(t *testing.T, slot uint64, blockHeight uint64, accounts map[string]lookupMockAccount, sendCalls *atomic.Int32) *chain.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any               `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "sendTransaction":
			if sendCalls != nil {
				sendCalls.Add(1)
			}
			t.Errorf("sendTransaction MUST NOT be called on frozen retired-authority lookup operations")
			http.Error(w, "forbidden send", http.StatusInternalServerError)
		case "getLatestBlockhash":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": slot},
					"value": map[string]any{
						"blockhash":            sdk.Hash([32]byte{11}).String(),
						"lastValidBlockHeight": blockHeight + 100,
					},
				},
			})
		case "getSignatureStatuses":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": slot},
					"value":   []any{nil},
				},
			})
		case "getEpochInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"absoluteSlot": slot,
					"blockHeight":  blockHeight,
					"epoch":        uint64(1),
					"slotIndex":    uint64(1),
					"slotsInEpoch": uint64(432000),
				},
			})
		case "getBlockHeight":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  blockHeight,
			})
		case "getMultipleAccounts":
			var keys []string
			if err := json.Unmarshal(req.Params[0], &keys); err != nil {
				http.Error(w, "bad keys", http.StatusBadRequest)
				return
			}
			values := make([]any, len(keys))
			for i, k := range keys {
				if acc, ok := accounts[k]; ok {
					values[i] = map[string]any{
						"lamports":   acc.lamports,
						"owner":      acc.owner,
						"executable": false,
						"rentEpoch":  0,
						"data":       []string{base64.StdEncoding.EncodeToString(acc.data), "base64"},
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"context": map[string]any{"slot": slot},
					"value":   values,
				},
			})
		default:
			t.Errorf("unexpected rpc method %q", req.Method)
			http.Error(w, "unexpected method", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	client, err := chain.New(srv.URL, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestFrozenALTSubmittedExtendNeverRebroadcastsWithExistingPermit(t *testing.T) {
	pool := fleetexecLookupTestPool(t)
	ctx := t.Context()

	// Use the test fixture key as a signed packet, then mark the table frozen_retired_authority=true.
	// Also test with retired authority key via real migration 0154.
	signerKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{55}, 32))
	signerPub := sdk.PublicKeyFromBytes(signerKey.Public().(ed25519.PublicKey)).String()
	freshAuthority := "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV"
	tableAddr, err := lookupDerivedAddress(signerPub, 500)
	if err != nil {
		t.Fatal(err)
	}
	prefix := []string{sdk.SystemProgramID.String()}
	ext := []string{sdk.TokenProgramID.String()}

	var familyID, tableID, opID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_families(cluster,kind,logical_name,provisioning_authority,payer,desired_state,active_generation,hard_capacity,largest_atomic_expansion,safety_margin,allocation_high_water,planner_version,catalog_version) VALUES('mainnet-beta','vault_shards','vault-shards',$1,$1,'active',0,256,20,8,228,'v2','v1') RETURNING id`, signerPub).Scan(&familyID); err != nil {
		t.Fatal(err)
	}
	addrJSON, _ := json.Marshal(prefix)
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_lookup_tables(cluster,scope,table_address,authority,payer,status,durable,address_count,address_hash,addresses,family_id,allocation_kind,generation,shard_ordinal,desired_state,accepting_allocations,allocation_high_water,reserved_address_count,usable_address_count,mutation_epoch,last_verified_slot,last_extended_slot) VALUES('mainnet-beta','reusable:vault-shards:g0:s0',$1,$2,$2,'usable',true,1,$3,$4,$5,'vault_shard',0,0,'active',true,228,1,1,1,1000,900) RETURNING id`, tableAddr, signerPub, lookupOrderedAddressHash(prefix), addrJSON, familyID).Scan(&tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_addresses(route_lookup_table_id,address,ordinal,added_slot,usable_after_slot,last_verified_slot,last_verified_at) VALUES($1,$2,0,900,901,1000,now())`, tableID, prefix[0]); err != nil {
		t.Fatal(err)
	}
	intent := LookupIntent{
		Cluster:       "mainnet-beta",
		OperationID:   1,
		FamilyID:      familyID,
		TableID:       tableID,
		Kind:          LookupExtend,
		TableAddress:  tableAddr,
		Authority:     signerPub,
		Payer:         signerPub,
		Generation:    0,
		MutationEpoch: 1,
		Prefix:        prefix,
		Extension:     ext,
	}
	wire, err := signLookupMutation(intent, sdk.Hash([32]byte{19}).String(), 1150, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	opCtx, _ := json.Marshal(lookupSignedContext{
		SignedTransaction:  base64.StdEncoding.EncodeToString(wire.SignedTransaction),
		SigningContextSlot: 1000,
		BroadcastCount:     1,
	})
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_operations(family_id,route_lookup_table_id,operation_kind,operation_state,idempotency_key,mutation_epoch,target_generation,target_shard_ordinal,transaction_signature,message_hash,recent_blockhash,last_valid_block_height,submitted_at,operation_context) VALUES($1,$2,'extend','submitted','idem-extend-1',1,0,0,$3,$4,$5,$6,now(),$7) RETURNING id`,
		familyID, tableID, wire.TransactionSignature, wire.MessageHash, wire.RecentBlockhash, wire.LastValidBlockHeight, opCtx).Scan(&opID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_operation_addresses(operation_id,address,ordinal) VALUES($1,$2,0)`, opID, ext[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioner_controls(cluster,paused,reason,updated_by,control_epoch) VALUES('mainnet-beta',false,'test','test',1)`); err != nil {
		t.Fatal(err)
	}
	// Seed an existing unresolved broadcast permit (exact state before migration 0154).
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioner_broadcast_permits(cluster,operation_id,fencing_token,control_epoch,transaction_signature,message_hash,permit_state) VALUES('mainnet-beta',$1,1,1,$2,$3,'granted')`, opID, wire.TransactionSignature, wire.MessageHash); err != nil {
		t.Fatal(err)
	}

	applyMigration0154(t, pool)
	// Freeze the table and rotate family authority to J4dw.
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.route_lookup_tables SET frozen_retired_authority=true,accepting_allocations=false WHERE id=$1`, tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_families SET provisioning_authority=$1,payer=$1 WHERE id=$2`, freshAuthority, familyID); err != nil {
		t.Fatal(err)
	}

	store := &Store{pool: pool}
	op, err := store.LeaseLookupOperation(ctx, "mainnet-beta", "worker-1", 30*time.Second, false)
	if err != nil || op == nil {
		t.Fatalf("LeaseLookupOperation: op=%v err=%v", op, err)
	}
	if !op.TableFrozen {
		t.Fatal("expected op.TableFrozen == true for frozen table")
	}
	attempt, err := lookupAttemptOf(*op)
	if err != nil {
		t.Fatalf("lookupAttemptOf: %v", err)
	}
	// Direct RecordLookupSend MUST refuse even though an unresolved broadcast permit exists.
	if err := store.RecordLookupSend(ctx, *op, attempt); !errors.Is(err, errRetiredLookupAuthority) {
		t.Fatalf("RecordLookupSend(frozen with existing permit) = %v, want errRetiredLookupAuthority", err)
	}
	var broadcastCount int
	if err := pool.QueryRow(ctx, `SELECT (operation_context->>'broadcastCount')::int FROM loyal_yield.lookup_table_operations WHERE id=$1`, opID).Scan(&broadcastCount); err != nil {
		t.Fatal(err)
	}
	if broadcastCount != 1 {
		t.Fatalf("broadcastCount = %d after refused RecordLookupSend, want unchanged 1", broadcastCount)
	}

	// Release lease and run full LookupWorker.Tick with expired blockHeight; must observe-only and cancel without calling sendTransaction.
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_operations SET lease_owner=NULL,lease_expires_at=NULL WHERE id=$1`, opID); err != nil {
		t.Fatal(err)
	}
	var sendCalls atomic.Int32
	mockRPC := newLookupMockRPC(t, 2000, 2000, map[string]lookupMockAccount{
		sdk.SysVarSlotHashesPubkey.String(): {owner: sdk.SysVarPubkey.String(), lamports: 1, data: encodeTestSlotHashes(2000, 1999, 1998)},
		tableAddr:                           {owner: lookupProgram, lamports: 2_000_000, data: encodeTestALTAccount(signerPub, math.MaxUint64, 900, prefix)},
	}, &sendCalls)
	worker, err := NewLookupWorker(store, mockRPC, LookupWorkerConfig{
		Cluster:      "mainnet-beta",
		Owner:        "worker-2",
		LeaseTTL:     30 * time.Second,
		TickDeadline: 10 * time.Second,
		PollInterval: time.Second,
		Budget:       LookupBudget{MaximumLamports: 1_000_000_000, RollingWindow: time.Hour},
		Facts:        engine.NewFacts(prometheus.NewRegistry()),
	}, func(context.Context, string) (ed25519.PrivateKey, error) {
		return nil, errors.New("must not sign")
	})
	if err != nil {
		t.Fatal(err)
	}
	worked, err := worker.Tick(ctx)
	if err != nil || !worked {
		t.Fatalf("LookupWorker.Tick: worked=%v err=%v", worked, err)
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("sendTransaction calls = %d, want 0", sendCalls.Load())
	}
	var state, permitState string
	var historyLen int
	if err := pool.QueryRow(ctx, `SELECT operation_state,jsonb_array_length(COALESCE(operation_context->'attempt_history','[]'::jsonb)) FROM loyal_yield.lookup_table_operations WHERE id=$1`, opID).Scan(&state, &historyLen); err != nil {
		t.Fatal(err)
	}
	if state != "cancelled" || historyLen != 1 {
		t.Fatalf("after expired observation: state=%q historyLen=%d, want cancelled and 1", state, historyLen)
	}
	if err := pool.QueryRow(ctx, `SELECT permit_state FROM loyal_yield.lookup_table_provisioner_broadcast_permits WHERE operation_id=$1`, opID).Scan(&permitState); err != nil {
		t.Fatal(err)
	}
	if permitState != "expired" {
		t.Fatalf("permit_state = %q, want expired", permitState)
	}
}

func TestFrozenALTPreparingBindingRetiredWithoutStarvingReplacementPlanning(t *testing.T) {
	pool := fleetexecLookupTestPool(t)
	ctx := t.Context()

	freshAuthority := "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV"
	sharedAddr := sdk.TokenProgramID.String()
	vaultAddr1 := sdk.SystemProgramID.String()
	vaultAddr2 := sdk.SPLAssociatedTokenAccountProgramID.String()
	sharedTableAddr, err := lookupDerivedAddress(freshAuthority, 900)
	if err != nil {
		t.Fatal(err)
	}
	frozenTableAddr, err := lookupDerivedAddress(retiredLookupAuthority62JLk, 800)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioner_controls(cluster,paused,reason,updated_by,control_epoch) VALUES('mainnet-beta',false,'test','test',1)`); err != nil {
		t.Fatal(err)
	}
	var policyID, vaultID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_policies(settings,authority,policy_seed,policy_account,vault_index,vault_pubkey,delegated_signers,threshold,last_seen_slot,last_seen_signature) VALUES('5YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6',$1,1,'3YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6',1,'2YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6',ARRAY[$1],1,1000,'sig1') RETURNING id`, freshAuthority).Scan(&policyID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.managed_vaults(settings,vault_index,vault_pubkey,active_policy_id,active) VALUES('5YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6',1,'2YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6',$1,true) RETURNING id`, policyID).Scan(&vaultID); err != nil {
		t.Fatal(err)
	}

	// Seed active shared_market family + active catalog revision/head + usable shared shard.
	var sharedFamilyID, sharedManifestID, sharedRevID, sharedTableID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_families(cluster,kind,logical_name,provisioning_authority,payer,desired_state,active_generation,hard_capacity,largest_atomic_expansion,safety_margin,allocation_high_water,planner_version,catalog_version) VALUES('mainnet-beta','shared_market','shared-market',$1,$1,'active',0,256,20,8,228,'v2','v1') RETURNING id`, freshAuthority).Scan(&sharedFamilyID); err != nil {
		t.Fatal(err)
	}
	sharedManifestAddrs := []LookupManifestAddress{{Address: sharedAddr, SemanticClass: "shared_market", Ordinal: 0, Role: "program", Writable: false}}
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_manifests(family_id,subject_kind,subject_key,desired_set_hash,address_count,source_slot,planner_version,catalog_version) VALUES($1,'shared_market','shared:v1',$2,1,1000,'v2','v1') RETURNING id`, sharedFamilyID, lookupManifestHash(sharedManifestAddrs)).Scan(&sharedManifestID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_manifest_addresses(manifest_id,address,semantic_class,account_role,ordinal,is_writable) VALUES($1,$2,'shared_market','program',0,false)`, sharedManifestID, sharedAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_manifests SET sealed_at=now() WHERE id=$1`, sharedManifestID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_shared_market_catalog_revisions(family_id,manifest_id,catalog_revision,catalog_version,desired_set_hash,enabled_mints_hash,reserve_set_hash,address_count,source_slot,reason,updated_by) VALUES($1,$2,1,'v1',$3,$3,$3,1,1000,'test','test') RETURNING id`, sharedFamilyID, sharedManifestID, lookupManifestHash(sharedManifestAddrs)).Scan(&sharedRevID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_shared_market_catalog_heads(family_id,catalog_revision_id,target_generation,readiness_state,activated_at) VALUES($1,$2,0,'active',now())`, sharedFamilyID, sharedRevID); err != nil {
		t.Fatal(err)
	}
	sharedJSON, _ := json.Marshal([]string{sharedAddr})
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_lookup_tables(cluster,scope,table_address,authority,payer,status,durable,address_count,address_hash,addresses,family_id,allocation_kind,generation,shard_ordinal,desired_state,accepting_allocations,allocation_high_water,reserved_address_count,usable_address_count,mutation_epoch,last_verified_slot,last_extended_slot) VALUES('mainnet-beta','reusable:shared-market:g0:s0',$1,$2,$2,'usable',true,1,$3,$4,$5,'shared_market',0,0,'active',false,228,1,1,1,1000,900) RETURNING id`, sharedTableAddr, freshAuthority, lookupOrderedAddressHash([]string{sharedAddr}), sharedJSON, sharedFamilyID).Scan(&sharedTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_addresses(route_lookup_table_id,address,ordinal,added_slot,usable_after_slot,last_verified_slot,last_verified_at) VALUES($1,$2,0,900,901,1000,now())`, sharedTableID, sharedAddr); err != nil {
		t.Fatal(err)
	}

	// Seed vault_shards family initially owned by 62JLk with an active usable 62JLk table and a 'preparing' binding.
	var vaultFamilyID, frozenTableID, oldManifestID, staleBindingID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_families(cluster,kind,logical_name,provisioning_authority,payer,desired_state,active_generation,hard_capacity,largest_atomic_expansion,safety_margin,allocation_high_water,planner_version,catalog_version) VALUES('mainnet-beta','vault_shards','vault-shards',$1,$1,'active',0,256,20,8,228,'v2','v1') RETURNING id`, retiredLookupAuthority62JLk).Scan(&vaultFamilyID); err != nil {
		t.Fatal(err)
	}
	frozenJSON, _ := json.Marshal([]string{vaultAddr1})
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_lookup_tables(cluster,scope,table_address,authority,payer,status,durable,address_count,address_hash,addresses,family_id,allocation_kind,generation,shard_ordinal,desired_state,accepting_allocations,allocation_high_water,reserved_address_count,usable_address_count,mutation_epoch,last_verified_slot,last_extended_slot) VALUES('mainnet-beta','reusable:vault-shards:g0:s0',$1,$2,$2,'usable',true,1,$3,$4,$5,'vault_shard',0,0,'active',true,228,0,1,1,1000,900) RETURNING id`, frozenTableAddr, retiredLookupAuthority62JLk, lookupOrderedAddressHash([]string{vaultAddr1}), frozenJSON, vaultFamilyID).Scan(&frozenTableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_addresses(route_lookup_table_id,address,ordinal,added_slot,usable_after_slot,last_verified_slot,last_verified_at) VALUES($1,$2,0,900,901,1000,now())`, frozenTableID, vaultAddr1); err != nil {
		t.Fatal(err)
	}
	oldManifestAddrs := []LookupManifestAddress{{Address: vaultAddr1, SemanticClass: "vault", Ordinal: 0, Role: "vault", Writable: false}}
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_manifests(family_id,subject_kind,subject_key,vault_id,desired_set_hash,address_count,source_slot,planner_version,catalog_version) VALUES($1,'vault','vault:1:aggregate',$2,$3,1,1000,'v2','v1') RETURNING id`, vaultFamilyID, vaultID, lookupManifestHash(oldManifestAddrs)).Scan(&oldManifestID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_manifest_addresses(manifest_id,address,semantic_class,account_role,ordinal,is_writable) VALUES($1,$2,'vault','vault',0,false)`, oldManifestID, vaultAddr1); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_manifests SET sealed_at=now() WHERE id=$1`, oldManifestID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_vault_desired_heads(family_id,vault_id,binding_ordinal,manifest_id,desired_revision) VALUES($1,$2,0,$3,1)`, vaultFamilyID, vaultID, oldManifestID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_vault_bindings(vault_id,family_id,route_lookup_table_id,manifest_id,binding_ordinal,desired_head_revision,allocation_mode,reserved_capacity,lifecycle_state) VALUES($1,$2,$3,$4,0,1,'packed_shard',9,'preparing') RETURNING id`, vaultID, vaultFamilyID, frozenTableID, oldManifestID).Scan(&staleBindingID); err != nil {
		t.Fatal(err)
	}

	// Apply migration 0154 (freezes 62JLk table) and rotate family authority to J4dw.
	applyMigration0154(t, pool)
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_families SET provisioning_authority=$1,payer=$1 WHERE id=$2`, freshAuthority, vaultFamilyID); err != nil {
		t.Fatal(err)
	}

	// Enqueue a provisioning request for the vault so replacement planning should allocate a fresh shard.
	var reqID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_provisioning_requests(cluster,vault_id,request_status,route_fingerprint,requirements_fingerprint,desired_shared_hash,desired_vault_hash,desired_shared_address_count,desired_vault_address_count) VALUES('mainnet-beta',$1,'requested','route-fp-1','fp-1',$2,$3,1,2) RETURNING id`, vaultID, lookupManifestHash(sharedManifestAddrs), lookupOrderedAddressHash([]string{vaultAddr1, vaultAddr2})).Scan(&reqID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioning_request_addresses(request_id,address,semantic_class,account_role,ordinal,is_writable) VALUES($1,$2,'shared_market','program',0,false),($1,$3,'vault','vault',0,false),($1,$4,'vault','vault',1,false)`, reqID, sharedAddr, vaultAddr1, vaultAddr2); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_provisioning_requests SET sealed_at=now() WHERE id=$1`, reqID); err != nil {
		t.Fatal(err)
	}

	mockRPC := newLookupMockRPC(t, 2000, 2000, map[string]lookupMockAccount{
		sdk.SysVarSlotHashesPubkey.String(): {owner: sdk.SysVarPubkey.String(), lamports: 1, data: encodeTestSlotHashes(2000, 1999, 1998)},
		sharedTableAddr:                     {owner: lookupProgram, lamports: 2_000_000, data: encodeTestALTAccount(freshAuthority, math.MaxUint64, 900, []string{sharedAddr})},
		frozenTableAddr:                     {owner: lookupProgram, lamports: 2_000_000, data: encodeTestALTAccount(retiredLookupAuthority62JLk, math.MaxUint64, 900, []string{vaultAddr1})},
	}, nil)

	planner, err := NewLookupPlanner(&Store{pool: pool}, mockRPC, LookupPlannerConfig{
		Cluster:            "mainnet-beta",
		Owner:              "planner-1",
		LeaseTTL:           30 * time.Second,
		TickDeadline:       10 * time.Second,
		PollInterval:       time.Second,
		CatalogInterval:    time.Hour,
		GrowthReservation:  SourceGrowthReservation,
		MaximumVaultCohort: SourceMaximumVaultCohort,
		Facts:              engine.NewFacts(prometheus.NewRegistry()),
	})
	if err != nil {
		t.Fatal(err)
	}
	planner.nextCatalog = time.Now().Add(time.Hour)

	// Verify lookupActivationCandidates skips the frozen table's preparing binding.
	candidates, err := planner.lookupActivationCandidates(ctx)
	if err != nil {
		t.Fatalf("lookupActivationCandidates: %v", err)
	}
	if len(candidates) != 0 {
		t.Fatalf("lookupActivationCandidates returned %+v for frozen table, want 0", candidates)
	}

	// Run planner tick: must retire stale preparing binding on frozen table AND allocate fresh shard without starvation!
	worked, err := planner.Tick(ctx)
	if err != nil || !worked {
		t.Fatalf("LookupPlanner.Tick: worked=%v err=%v", worked, err)
	}

	var staleState string
	if err := pool.QueryRow(ctx, `SELECT lifecycle_state FROM loyal_yield.lookup_table_vault_bindings WHERE id=$1`, staleBindingID).Scan(&staleState); err != nil {
		t.Fatal(err)
	}
	if staleState != "failed" {
		t.Fatalf("stale preparing binding on frozen table state = %q, want failed", staleState)
	}

	var freshTables int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM loyal_yield.route_lookup_tables WHERE family_id=$1 AND authority=$2 AND NOT frozen_retired_authority`, vaultFamilyID, freshAuthority).Scan(&freshTables); err != nil {
		t.Fatal(err)
	}
	if freshTables != 1 {
		t.Fatalf("fresh replacement tables = %d, want 1", freshTables)
	}

	var queuedCreates int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM loyal_yield.lookup_table_operations o JOIN loyal_yield.route_lookup_tables t ON t.id=o.route_lookup_table_id WHERE o.family_id=$1 AND o.operation_kind='create' AND t.authority=$2`, vaultFamilyID, freshAuthority).Scan(&queuedCreates); err != nil {
		t.Fatal(err)
	}
	if queuedCreates != 1 {
		t.Fatalf("queued fresh create operations = %d, want 1", queuedCreates)
	}
}

func TestExpiredSignedCloseOnFrozenTableReconcilesToCancelled(t *testing.T) {
	pool := fleetexecLookupTestPool(t)
	ctx := t.Context()

	signerKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{66}, 32))
	signerPub := sdk.PublicKeyFromBytes(signerKey.Public().(ed25519.PublicKey)).String()
	freshAuthority := "J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV"
	tableAddr, err := lookupDerivedAddress(signerPub, 400)
	if err != nil {
		t.Fatal(err)
	}
	prefix := []string{sdk.SystemProgramID.String()}
	const deactivationSlot uint64 = 1002

	var familyID, tableID, opID int64
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_families(cluster,kind,logical_name,provisioning_authority,payer,desired_state,active_generation,hard_capacity,largest_atomic_expansion,safety_margin,allocation_high_water,planner_version,catalog_version) VALUES('mainnet-beta','vault_shards','vault-shards',$1,$1,'active',1,256,20,8,228,'v2','v1') RETURNING id`, signerPub).Scan(&familyID); err != nil {
		t.Fatal(err)
	}
	addrJSON, _ := json.Marshal(prefix)
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.route_lookup_tables(cluster,scope,table_address,authority,payer,status,durable,address_count,address_hash,addresses,family_id,allocation_kind,generation,shard_ordinal,desired_state,accepting_allocations,allocation_high_water,reserved_address_count,usable_address_count,mutation_epoch,last_verified_slot,last_extended_slot,deactivated_slot) VALUES('mainnet-beta','reusable:vault-shards:g0:s0',$1,$2,$2,'deactivated',true,1,$3,$4,$5,'vault_shard',0,0,'deactivated',false,228,0,0,2,1005,900,$6) RETURNING id`, tableAddr, signerPub, lookupOrderedAddressHash(prefix), addrJSON, familyID, int64(deactivationSlot)).Scan(&tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_addresses(route_lookup_table_id,address,ordinal,added_slot,usable_after_slot,last_verified_slot,last_verified_at) VALUES($1,$2,0,900,901,1005,now())`, tableID, prefix[0]); err != nil {
		t.Fatal(err)
	}

	deactCopy := deactivationSlot
	closeIntent := LookupIntent{
		Cluster:                  "mainnet-beta",
		OperationID:              1,
		FamilyID:                 familyID,
		TableID:                  tableID,
		Kind:                     LookupClose,
		TableAddress:             tableAddr,
		Authority:                signerPub,
		Payer:                    signerPub,
		Recipient:                signerPub,
		Generation:               0,
		MutationEpoch:            2,
		ExpectedDeactivationSlot: &deactCopy,
		Prefix:                   prefix,
	}
	wire, err := signLookupMutation(closeIntent, sdk.Hash([32]byte{29}).String(), 1150, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately omit expectedDeactivationSlot from operation_context (pre-existing prod state)
	// so loadLeasedLookup MUST populate it from route_lookup_tables.deactivated_slot.
	opCtx, _ := json.Marshal(map[string]any{
		"signedTransaction":                   base64.StdEncoding.EncodeToString(wire.SignedTransaction),
		"signingContextSlot":                  1100,
		"broadcastCount":                      1,
		"signedExpectedReclaimedRentLamports": 2_000_000,
	})
	if err := pool.QueryRow(ctx, `INSERT INTO loyal_yield.lookup_table_operations(family_id,route_lookup_table_id,operation_kind,operation_state,idempotency_key,mutation_epoch,target_generation,target_shard_ordinal,transaction_signature,message_hash,recent_blockhash,last_valid_block_height,submitted_at,operation_context) VALUES($1,$2,'close','submitted','idem-close-1',2,0,0,$3,$4,$5,$6,now(),$7) RETURNING id`,
		familyID, tableID, wire.TransactionSignature, wire.MessageHash, wire.RecentBlockhash, wire.LastValidBlockHeight, opCtx).Scan(&opID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioner_controls(cluster,paused,reason,updated_by,control_epoch) VALUES('mainnet-beta',false,'test','test',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO loyal_yield.lookup_table_provisioner_broadcast_permits(cluster,operation_id,fencing_token,control_epoch,transaction_signature,message_hash,permit_state) VALUES('mainnet-beta',$1,1,1,$2,$3,'granted')`, opID, wire.TransactionSignature, wire.MessageHash); err != nil {
		t.Fatal(err)
	}

	applyMigration0154(t, pool)
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.route_lookup_tables SET frozen_retired_authority=true,accepting_allocations=false WHERE id=$1`, tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE loyal_yield.lookup_table_families SET provisioning_authority=$1,payer=$1 WHERE id=$2`, freshAuthority, familyID); err != nil {
		t.Fatal(err)
	}

	var sendCalls atomic.Int32
	mockRPC := newLookupMockRPC(t, 2000, 2000, map[string]lookupMockAccount{
		sdk.SysVarSlotHashesPubkey.String(): {owner: sdk.SysVarPubkey.String(), lamports: 1, data: encodeTestSlotHashes(2000, 1999, 1998)},
		tableAddr:                           {owner: lookupProgram, lamports: 2_000_000, data: encodeTestALTAccount(signerPub, deactivationSlot, 900, prefix)},
	}, &sendCalls)

	worker, err := NewLookupWorker(&Store{pool: pool}, mockRPC, LookupWorkerConfig{
		Cluster:      "mainnet-beta",
		Owner:        "worker-close-1",
		LeaseTTL:     30 * time.Second,
		TickDeadline: 10 * time.Second,
		PollInterval: time.Second,
		Budget:       LookupBudget{MaximumLamports: 1_000_000_000, RollingWindow: time.Hour},
		Facts:        engine.NewFacts(prometheus.NewRegistry()),
	}, func(context.Context, string) (ed25519.PrivateKey, error) {
		return nil, errors.New("must not sign")
	})
	if err != nil {
		t.Fatal(err)
	}

	worked, err := worker.Tick(ctx)
	if err != nil || !worked {
		t.Fatalf("LookupWorker.Tick(expired close): worked=%v err=%v", worked, err)
	}
	if sendCalls.Load() != 0 {
		t.Fatalf("sendTransaction calls = %d, want 0", sendCalls.Load())
	}

	var state, errCode string
	var leaseOwner *string
	var historyLen int
	if err := pool.QueryRow(ctx, `SELECT operation_state,COALESCE(error_code,''),lease_owner,jsonb_array_length(COALESCE(operation_context->'attempt_history','[]'::jsonb)) FROM loyal_yield.lookup_table_operations WHERE id=$1`, opID).Scan(&state, &errCode, &leaseOwner, &historyLen); err != nil {
		t.Fatal(err)
	}
	if state != "cancelled" {
		t.Fatalf("expired close operation_state = %q (error_code=%q), want cancelled (not needs_reconcile/chain_drift)", state, errCode)
	}
	if historyLen != 1 {
		t.Fatalf("attempt_history length = %d, want 1", historyLen)
	}
	if leaseOwner != nil {
		t.Fatalf("lease_owner = %q, want NULL (released)", *leaseOwner)
	}
}
