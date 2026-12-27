package webapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

func encodeTestSquadsSettings(t *testing.T, owner solana.PublicKey, policySeed *uint64) []byte {
	t.Helper()
	var b bytes.Buffer
	write := func(v any) {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	b.Write(squads.SettingsDiscriminator[:])
	b.Write(make([]byte, 16)) // seed
	b.Write(owner[:])         // settings_authority
	write(uint16(1))          // threshold
	write(uint32(0))          // time_lock
	write(uint64(0))          // transaction_index
	write(uint64(0))          // stale_transaction_index
	write(uint8(0))           // archival_authority = None
	write(uint64(0))          // archivable_after
	write(uint8(255))         // bump
	write(uint32(1))          // signers len
	b.Write(owner[:])
	write(squads.FullPermissions)
	write(uint8(1)) // account_utilization
	if policySeed == nil {
		write(uint8(0))
	} else {
		write(uint8(1))
		write(*policySeed)
	}
	write(uint8(0)) // reserved
	return b.Bytes()
}

func encodeTestSquadsProgramPolicy(
	t *testing.T,
	settings solana.PublicKey,
	seed uint64,
	delegate solana.PublicKey,
	vaultIndex uint8,
	constraints []squads.InstructionConstraintView,
) []byte {
	t.Helper()
	_, bump, err := squads.PolicyAddress(settings, seed)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	write := func(v any) {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	writeData := func(constraints []squads.DataConstraintView) {
		write(uint32(len(constraints)))
		for _, dc := range constraints {
			write(dc.DataOffset)
			write(dc.DataValue.Kind)
			switch dc.DataValue.Kind {
			case squads.ValueBytes:
				write(uint32(len(dc.DataValue.Bytes)))
				b.Write(dc.DataValue.Bytes)
			case squads.ValueU8:
				write(dc.DataValue.U8)
			case squads.ValueU64:
				write(dc.DataValue.U64)
			default:
				t.Fatalf("unsupported test data value kind %d", dc.DataValue.Kind)
			}
			write(uint8(dc.Operator))
		}
	}
	b.Write(squads.PolicyDiscriminator[:])
	b.Write(settings[:])
	write(seed)
	write(bump)
	write(uint64(0)) // transaction_index
	write(uint64(0)) // stale_transaction_index
	write(uint32(1)) // signers len
	b.Write(delegate[:])
	write(squads.FullPermissions)
	write(uint16(1)) // threshold
	write(uint32(0)) // time_lock
	write(uint8(3))  // kind = ProgramInteraction
	write(vaultIndex)
	write(uint32(len(constraints)))
	for _, c := range constraints {
		b.Write(c.ProgramID[:])
		write(uint32(len(c.AccountConstraints)))
		for _, ac := range c.AccountConstraints {
			write(ac.AccountIndex)
			if ac.Pubkeys != nil {
				write(uint8(0)) // pubkey list variant
				write(uint32(len(ac.Pubkeys)))
				for _, pk := range ac.Pubkeys {
					b.Write(pk[:])
				}
			} else {
				write(uint8(1)) // account data variant
				writeData(ac.AccountData)
			}
			if ac.Owner == nil {
				write(uint8(0))
			} else {
				write(uint8(1))
				b.Write(ac.Owner[:])
			}
		}
		writeData(c.DataConstraints)
	}
	write(uint8(0))           // pre_hook = None
	write(uint8(0))           // post_hook = None
	write(uint32(0))          // spending_limits len
	write(int64(0))           // start_timestamp
	write(uint8(0))           // expiration = None
	b.Write(make([]byte, 32)) // reserved
	return b.Bytes()
}

type testChainAccount struct {
	owner    solana.PublicKey
	lamports uint64
	data     []byte
}

func newMockAccountsChain(t *testing.T, accounts map[solana.PublicKey]testChainAccount) *chain.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any               `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode rpc req: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if req.Method == "getMinimumBalanceForRentExemption" {
			var size uint64
			if err := json.Unmarshal(req.Params[0], &size); err != nil {
				t.Errorf("decode rent size: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": (128 + size) * 2_575})
			return
		}
		if req.Method != "getMultipleAccounts" {
			t.Errorf("unexpected rpc method %q", req.Method)
			http.Error(w, "unexpected method", http.StatusBadRequest)
			return
		}
		var keys []string
		if err := json.Unmarshal(req.Params[0], &keys); err != nil {
			t.Errorf("decode keys: %v", err)
			http.Error(w, "bad keys", http.StatusBadRequest)
			return
		}
		values := make([]any, len(keys))
		for i, k := range keys {
			pk := solana.MustPublicKeyFromBase58(k)
			if acc, ok := accounts[pk]; ok {
				values[i] = map[string]any{
					"lamports":   acc.lamports,
					"owner":      acc.owner.String(),
					"executable": false,
					"rentEpoch":  0,
					"data":       []string{base64.StdEncoding.EncodeToString(acc.data), "base64"},
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"context": map[string]any{"slot": 350_000_000},
				"value":   values,
			},
		})
	}))
	t.Cleanup(srv.Close)
	client, err := chain.New(srv.URL, 5*time.Second)
	if err != nil {
		t.Fatalf("chain.New: %v", err)
	}
	return client
}

func decodeWireOperationInstruction(t *testing.T, op DepositWirePreparedOperation) squads.Instruction {
	t.Helper()
	if len(op.Instructions) != 1 {
		t.Fatalf("expected 1 instruction, got %d", len(op.Instructions))
	}
	return decodeWireInstruction(t, op.Instructions[0])
}

func decodeWireInstruction(t *testing.T, wireIx DepositWireInstruction) squads.Instruction {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(wireIx.DataBase64)
	if err != nil {
		t.Fatalf("decode instruction data: %v", err)
	}
	metas := make([]solana.AccountMeta, 0, len(wireIx.Keys))
	for _, k := range wireIx.Keys {
		metas = append(metas, solana.AccountMeta{
			PublicKey:  solana.MustPublicKeyFromBase58(k.Pubkey),
			IsSigner:   k.IsSigner,
			IsWritable: k.IsWritable,
		})
	}
	return squads.Instruction{
		ProgramID: solana.MustPublicKeyFromBase58(wireIx.ProgramID),
		Accounts:  metas,
		Data:      data,
	}
}

func extractRemovedPoliciesFromSyncInstruction(t *testing.T, data []byte) []solana.PublicKey {
	t.Helper()
	if len(data) < 13 || !bytes.Equal(data[:8], squads.ExecuteSettingsTransactionSyncDiscriminator[:]) {
		t.Fatalf("instruction does not carry executeSettingsTransactionSync discriminator")
	}
	actionCount := binary.LittleEndian.Uint32(data[9:13])
	if actionCount == 0 {
		t.Fatal("zero actions in executeSettingsTransactionSync")
	}
	// Squads SBF returns InstructionError::UnbalancedInstruction when
	// PolicyRemove precedes PolicyCreate; PolicyCreate (tag 7) MUST appear
	// FIRST when present, followed by PolicyRemove (tag 9 + 32-byte pubkey)
	// actions right before the trailing 1-byte memo=None (0).
	if data[len(data)-1] != 0 {
		t.Fatalf("expected trailing noMemo byte 0, got %d", data[len(data)-1])
	}
	removeCount := int(actionCount)
	if data[13] == 7 {
		removeCount = int(actionCount) - 1
	} else if data[13] != 9 {
		t.Fatalf("unexpected first action tag %d (want 7=PolicyCreate or 9=PolicyRemove)", data[13])
	}
	if removeCount == 0 {
		return nil
	}
	tailStart := len(data) - 1 - removeCount*33
	if tailStart < 13 {
		t.Fatalf("unexpected sync instruction layout (len=%d, removeCount=%d)", len(data), removeCount)
	}
	out := make([]solana.PublicKey, 0, removeCount)
	for i := 0; i < removeCount; i++ {
		off := tailStart + i*33
		if data[off] != 9 {
			t.Fatalf("expected PolicyRemove action tag 9 at offset %d, got %d", off, data[off])
		}
		var pk solana.PublicKey
		copy(pk[:], data[off+1:off+33])
		out = append(out, pk)
	}
	return out
}

func testEarnAccount(t *testing.T) EarnAccount {
	t.Helper()
	wallet := solana.MustPublicKeyFromBase58("J4dwgp9ahWd3Mm4zjo34hx3EkLUNZiH3av9aKEqKbDJV")
	settings := solana.MustPublicKeyFromBase58("5YQ78RwqukvCcykpmjmgRFmbEUeAgLpuVDxx1xNZnHD6")
	vault, _, err := squads.SmartAccountAddress(settings, earnprep.EarnVaultIndex)
	if err != nil {
		t.Fatal(err)
	}
	return EarnAccount{
		Principal: Principal{Wallet: wallet, Settings: settings, SmartAccount: vault},
		Vault:     vault,
		Cluster:   LoyalMainnetBeta,
	}
}

func TestPolicyRotationDetectionRefusesReuseAndFlipsCleanly(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	routePDA, _, err := squads.PolicyAddress(account.Settings, 1)
	if err != nil {
		t.Fatal(err)
	}
	setupPDA, _, err := squads.PolicyAddress(account.Settings, 2)
	if err != nil {
		t.Fatal(err)
	}
	seed2 := uint64(2)
	accounts := map[solana.PublicKey]testChainAccount{
		account.Settings: {
			owner:    squads.ProgramID,
			lamports: 3_000_000,
			data:     encodeTestSquadsSettings(t, account.Wallet, &seed2),
		},
		routePDA: {
			owner:    squads.ProgramID,
			lamports: 4_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
		},
		setupPDA: {
			owner:    squads.ProgramID,
			lamports: 3_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
		},
	}

	client := newMockAccountsChain(t, accounts)
	routes := earnRoutes{Earn: Earn{Chain: client, Cluster: Mainnet, PolicySigner: freshSigner}}

	// (a1) Detect retired 62JLk policies on Settings -> PolicyRotationRequired=true.
	detected := routes.detectEarnPolicyRotation(context.Background(), account, nil)
	retiredAddrs := detected.RetiredPolicyAddresses
	wantAddrs := []string{routePDA.String(), setupPDA.String()}
	if !slices.Equal(retiredAddrs, wantAddrs) || !detected.Required {
		t.Fatalf("detectEarnPolicyRotation = %+v, want retired %v and Required", detected, wantAddrs)
	}
	stateResp := EarnStateResponse{
		PolicyRotationRequired: len(retiredAddrs) > 0,
		RetiredPolicyAddresses: retiredAddrs,
		PolicySignerPublicKey:  freshSigner.String(),
		ProgramID:              squads.ProgramID.String(),
		SettingsPda:            account.Settings.String(),
	}
	rawJSON, err := json.Marshal(stateResp)
	if err != nil {
		t.Fatal(err)
	}
	var decodedState map[string]any
	if err := json.Unmarshal(rawJSON, &decodedState); err != nil {
		t.Fatal(err)
	}
	if decodedState["policyRotationRequired"] != true {
		t.Fatalf("expected policyRotationRequired=true in JSON, got %v", decodedState["policyRotationRequired"])
	}

	// (a2) dprep resolvePolicy MUST refuse reuse of 62JLk policy (both known and scan paths).
	dprep := dprepRoutes{earnRoutes: routes}
	for _, tc := range []struct {
		name  string
		known *dprepKnownRoute
	}{
		{name: "known_route", known: &dprepKnownRoute{account: routePDA, seed: 1}},
		{name: "scan_policies", known: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dprep.resolvePolicy(context.Background(), account, depositTokenProgramID, tc.known)
			if err == nil {
				t.Fatal("expected resolvePolicy to refuse reusing 62JLk-signed policy")
			}
			var refused *routeError
			if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "earn_policy_rotation_required" {
				t.Fatalf("got error %T (%v), want 409 earn_policy_rotation_required", err, err)
			}
		})
	}

	// (a3) After rotation (62JLk policies closed, fresh PolicySigner policies installed at seeds 3 & 4),
	// PolicyRotationRequired flips cleanly back to false and is omitted from JSON.
	newRoutePDA, _, err := squads.PolicyAddress(account.Settings, 3)
	if err != nil {
		t.Fatal(err)
	}
	newSetupPDA, _, err := squads.PolicyAddress(account.Settings, 4)
	if err != nil {
		t.Fatal(err)
	}
	seed4 := uint64(4)
	delete(accounts, routePDA)
	delete(accounts, setupPDA)
	accounts[account.Settings] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_000_000,
		data:     encodeTestSquadsSettings(t, account.Wallet, &seed4),
	}
	accounts[newRoutePDA] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 4_500_000,
		data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
	}
	accounts[newSetupPDA] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_500_000,
		data:     encodeTestSquadsProgramPolicy(t, account.Settings, 4, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
	}

	after := routes.detectEarnPolicyRotation(context.Background(), account, nil)
	afterAddrs := after.RetiredPolicyAddresses
	if len(afterAddrs) != 0 || after.Required {
		t.Fatalf("expected no rotation owed after a complete rotation, got %+v", after)
	}
	cleanState := EarnStateResponse{
		PolicyRotationRequired: len(afterAddrs) > 0,
		RetiredPolicyAddresses: afterAddrs,
		PolicySignerPublicKey:  freshSigner.String(),
		ProgramID:              squads.ProgramID.String(),
		SettingsPda:            account.Settings.String(),
	}
	cleanJSON, err := json.Marshal(cleanState)
	if err != nil {
		t.Fatal(err)
	}
	var decodedClean map[string]any
	if err := json.Unmarshal(cleanJSON, &decodedClean); err != nil {
		t.Fatal(err)
	}
	if _, exists := decodedClean["policyRotationRequired"]; exists {
		t.Fatalf("expected policyRotationRequired to be omitted when false, got %s", string(cleanJSON))
	}
	if _, exists := decodedClean["retiredPolicyAddresses"]; exists {
		t.Fatalf("expected retiredPolicyAddresses to be omitted when empty, got %s", string(cleanJSON))
	}

	// And resolvePolicy succeeds with the fresh PolicySigner policies!
	resolved, err := dprep.resolvePolicy(context.Background(), account, depositTokenProgramID, nil)
	if err != nil {
		t.Fatalf("expected resolvePolicy to succeed after rotation, got %v", err)
	}
	if resolved.account != newRoutePDA || resolved.setupAccount == nil || *resolved.setupAccount != newSetupPDA {
		t.Fatalf("resolved = %+v, want route=%s setup=%s", resolved, newRoutePDA, newSetupPDA)
	}
}

func TestPrepareEarnPolicyRotationAtomicTxUnder1232BytesAndBoundedChunking(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("standard_two_retired_policies_creates_before_remove_and_two_txs", func(t *testing.T) {
		routePDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		setupPDA, _, _ := squads.PolicyAddress(account.Settings, 2)
		seed2 := uint64(2)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed2),
			},
			routePDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			setupPDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}

		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation: %v", err)
		}
		if len(resp.Transactions) != 2 {
			t.Fatalf("len(Transactions) = %d, want 2 (route rotate + setup finalize)", len(resp.Transactions))
		}
		if resp.AtomicSingleTx {
			t.Fatalf("expected AtomicSingleTx=false when len(Transactions)=%d (>1)", len(resp.Transactions))
		}
		if resp.EstimatedRefundLamports != 8_000_000 {
			t.Fatalf("EstimatedRefundLamports = %d, want 8000000", resp.EstimatedRefundLamports)
		}
		if resp.NewPolicySigner != freshSigner.String() || resp.RetiredSigner != retiredCompromisedRouterSigner.String() {
			t.Fatalf("signers mismatch: got new=%s retired=%s", resp.NewPolicySigner, resp.RetiredSigner)
		}
		if resp.FinalizePrepared == nil || resp.Persistence == nil {
			t.Fatal("expected FinalizePrepared and Persistence to be populated")
		}
		if len(resp.AdditionalRemovals) != 0 {
			t.Fatalf("expected no AdditionalRemovals for 2 retired policies, got %d", len(resp.AdditionalRemovals))
		}

		// Verify EVERY transaction serializes to <= 1232 bytes.
		for i, txEntry := range resp.Transactions {
			ix := decodeWireOperationInstruction(t, txEntry.Operation)
			compiled, err := earnprep.CompileV0(account.Wallet, depositPacketProbeBlockhash, []squads.Instruction{ix}, nil)
			if err != nil {
				t.Fatalf("tx[%d] CompileV0: %v", i, err)
			}
			wire, err := compiled.MarshalBinary()
			if err != nil {
				t.Fatalf("tx[%d] MarshalBinary: %v", i, err)
			}
			if len(wire) > depositMaxPacketBytes {
				t.Fatalf("tx[%d] serialized length %d exceeds Solana 1232-byte limit", i, len(wire))
			}
			if len(wire) != txEntry.SerializedBytes {
				t.Fatalf("tx[%d] reported SerializedBytes=%d != actual %d", i, txEntry.SerializedBytes, len(wire))
			}
		}

		// Verify primary atomic tx creates fresh route policy FIRST and removes BOTH 62JLk policies AFTER
		// (Squads SBF returns UnbalancedInstruction if PolicyRemove precedes PolicyCreate).
		primaryIx := decodeWireOperationInstruction(t, resp.Prepared)
		if primaryIx.Data[13] != 7 {
			t.Fatalf("primary tx first action tag = %d, want 7 (PolicyCreate before PolicyRemove)", primaryIx.Data[13])
		}
		wantNewRoutePDA, _, err := squads.PolicyAddress(account.Settings, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(primaryIx.Accounts) != 8 || primaryIx.Accounts[5].PublicKey != wantNewRoutePDA || !primaryIx.Accounts[5].IsWritable {
			t.Fatalf("primary tx accounts[5] = %+v (len=%d), want created writable route PDA %s before removed policies", primaryIx.Accounts[5], len(primaryIx.Accounts), wantNewRoutePDA)
		}
		if primaryIx.Accounts[6].PublicKey != routePDA || primaryIx.Accounts[7].PublicKey != setupPDA {
			t.Fatalf("primary tx removed accounts = [%s, %s], want [%s, %s]", primaryIx.Accounts[6].PublicKey, primaryIx.Accounts[7].PublicKey, routePDA, setupPDA)
		}
		actions, err := squads.DecodeSettingsActions(primaryIx)
		if err != nil {
			t.Fatalf("DecodeSettingsActions: %v", err)
		}
		if len(actions) != 1 {
			t.Fatalf("expected 1 PolicyCreate action in primary tx, got %d", len(actions))
		}
		if actions[0].PolicySeed != 3 {
			t.Fatalf("created route policy seed = %d, want 3", actions[0].PolicySeed)
		}
		if !slices.Equal(actions[0].DelegatedSigners, []solana.PublicKey{freshSigner}) {
			t.Fatalf("created route policy signers = %v, want [%s]", actions[0].DelegatedSigners, freshSigner)
		}
		if !actions[0].Payload.Policy.Equal(squads.Policy{VaultIndex: earnprep.EarnVaultIndex, Constraints: routeConstraints}) {
			t.Fatal("created route policy payload does not match canonical EarnRoutePayload")
		}
		removed := extractRemovedPoliciesFromSyncInstruction(t, primaryIx.Data)
		wantRemoved := []solana.PublicKey{routePDA, setupPDA}
		if !slices.Equal(removed, wantRemoved) {
			t.Fatalf("primary tx removed policies = %v, want %v", removed, wantRemoved)
		}
		for _, oldPDA := range wantRemoved {
			foundWritable := false
			for _, meta := range primaryIx.Accounts {
				if meta.PublicKey == oldPDA && meta.IsWritable {
					foundWritable = true
					break
				}
			}
			if !foundWritable {
				t.Fatalf("removed policy PDA %s missing or not writable in primary instruction metas", oldPDA)
			}
		}
	})

	t.Run("many_retired_policies_bounded_chunks_under_1232_bytes", func(t *testing.T) {
		const totalRetired = 10
		seed10 := uint64(totalRetired)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed10),
			},
		}
		var wantRemoved []solana.PublicKey
		for seed := uint64(1); seed <= totalRetired; seed++ {
			pda, _, err := squads.PolicyAddress(account.Settings, seed)
			if err != nil {
				t.Fatal(err)
			}
			wantRemoved = append(wantRemoved, pda)
			accounts[pda] = testChainAccount{
				owner:    squads.ProgramID,
				lamports: 2_000_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, seed, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
			}
		}

		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(10 policies): %v", err)
		}
		if resp.AtomicSingleTx {
			t.Fatal("10 retired policies + route create cannot fit in a single 1232-byte tx")
		}
		if len(resp.AdditionalRemovals) == 0 {
			t.Fatal("expected overflow WithdrawPolicyRemoveSync chunks in AdditionalRemovals")
		}

		var gotRemoved []solana.PublicKey
		seen := map[solana.PublicKey]bool{}
		for i, txEntry := range resp.Transactions {
			ix := decodeWireOperationInstruction(t, txEntry.Operation)
			compiled, err := earnprep.CompileV0(account.Wallet, depositPacketProbeBlockhash, []squads.Instruction{ix}, nil)
			if err != nil {
				t.Fatalf("tx[%d] CompileV0: %v", i, err)
			}
			wire, err := compiled.MarshalBinary()
			if err != nil {
				t.Fatalf("tx[%d] MarshalBinary: %v", i, err)
			}
			if len(wire) > depositMaxPacketBytes {
				t.Fatalf("tx[%d] serialized length %d exceeds 1232-byte limit", i, len(wire))
			}
			removed := extractRemovedPoliciesFromSyncInstruction(t, ix.Data)
			for _, pk := range removed {
				if seen[pk] {
					t.Fatalf("duplicate removal of policy %s in tx[%d]", pk, i)
				}
				seen[pk] = true
				gotRemoved = append(gotRemoved, pk)
			}
		}
		if !slices.Equal(gotRemoved, wantRemoved) {
			t.Fatalf("removed policies across chunks = %v, want %v", gotRemoved, wantRemoved)
		}
	})

	t.Run("no_retired_policies_with_complete_pair_returns_409", func(t *testing.T) {
		seed2 := uint64(2)
		freshRoutePDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		freshSetupPDA, _, _ := squads.PolicyAddress(account.Settings, 2)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed2),
			},
			freshRoutePDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			freshSetupPDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		_, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		var refused *routeError
		if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "policy_rotation_not_required" {
			t.Fatalf("got err %T (%v), want 409 policy_rotation_not_required", err, err)
		}
	})

	t.Run("resume_incomplete_rotation_route_only_creates_setup_without_duplicate_finalize", func(t *testing.T) {
		seed3 := uint64(3)
		freshRoutePDA, _, _ := squads.PolicyAddress(account.Settings, 3)
		wantSetupPDA, _, _ := squads.PolicyAddress(account.Settings, 4)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
			},
			freshRoutePDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(resume): %v", err)
		}
		if len(resp.Transactions) != 1 || !resp.AtomicSingleTx {
			t.Fatalf("expected 1 tx with AtomicSingleTx=true, got txs=%d atomic=%v", len(resp.Transactions), resp.AtomicSingleTx)
		}
		if resp.FinalizePrepared != nil {
			t.Fatal("FinalizePrepared MUST be nil when Prepared is already the setup creation tx")
		}
		if resp.Persistence == nil || resp.Persistence.PolicyAccount != freshRoutePDA.String() || resp.Persistence.PolicySeed != "3" ||
			resp.Persistence.SetupPolicyAccount != wantSetupPDA.String() || resp.Persistence.SetupPolicySeed != "4" {
			t.Fatalf("Persistence mismatch on resume: %+v", resp.Persistence)
		}
	})

	t.Run("non_adjacent_route_and_unrelated_next_seed_allocates_fresh_consecutive_pair", func(t *testing.T) {
		seed3 := uint64(3)
		route1PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		unrelated2PDA, _, _ := squads.PolicyAddress(account.Settings, 2)
		retired3PDA, _, _ := squads.PolicyAddress(account.Settings, 3)
		wantNewRoute, _, _ := squads.PolicyAddress(account.Settings, 4)
		wantNewSetup, _, _ := squads.PolicyAddress(account.Settings, 5)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
			},
			route1PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			unrelated2PDA: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, freshSigner, 0, routeConstraints),
			},
			retired3PDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, retiredCompromisedLegacyAuthority, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(non-adjacent): %v", err)
		}
		if len(resp.Transactions) != 2 || resp.AtomicSingleTx {
			t.Fatalf("expected 2 txs with AtomicSingleTx=false, got txs=%d atomic=%v", len(resp.Transactions), resp.AtomicSingleTx)
		}
		if resp.FinalizePrepared == nil {
			t.Fatal("expected FinalizePrepared for fresh (4,5) pair")
		}
		if resp.Persistence == nil || resp.Persistence.PolicyAccount != wantNewRoute.String() || resp.Persistence.PolicySeed != "4" ||
			resp.Persistence.SetupPolicyAccount != wantNewSetup.String() || resp.Persistence.SetupPolicySeed != "5" {
			t.Fatalf("expected fresh consecutive (4,5) pair, got Persistence=%+v", resp.Persistence)
		}
	})

	t.Run("complete_pair_with_remaining_retired_policy_single_tx_atomic", func(t *testing.T) {
		seed3 := uint64(3)
		retired1PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		route2PDA, _, _ := squads.PolicyAddress(account.Settings, 2)
		setup3PDA, _, _ := squads.PolicyAddress(account.Settings, 3)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
			},
			retired1PDA: {
				owner:    squads.ProgramID,
				lamports: 2_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			route2PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			setup3PDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(complete pair + retired): %v", err)
		}
		if len(resp.Transactions) != 1 || !resp.AtomicSingleTx {
			t.Fatalf("expected 1 tx with AtomicSingleTx=true, got txs=%d atomic=%v", len(resp.Transactions), resp.AtomicSingleTx)
		}
		if resp.FinalizePrepared != nil {
			t.Fatal("FinalizePrepared MUST be nil when canonical pair already exists")
		}
		if resp.Persistence == nil || resp.Persistence.PolicyAccount != route2PDA.String() || resp.Persistence.SetupPolicyAccount != setup3PDA.String() {
			t.Fatalf("Persistence mismatch: %+v", resp.Persistence)
		}
	})
}

func TestCompromisedPolicySignerFailsClosed(t *testing.T) {
	account := testEarnAccount(t)
	compromisedKeys := []struct {
		name string
		key  solana.PublicKey
	}{
		{name: "62JLk_retired_router", key: retiredCompromisedRouterSigner},
		{name: "BAqg_retired_authority", key: retiredCompromisedLegacyAuthority},
		{name: "9DAZ_interim_router", key: retiredCompromisedInterimRouterSigner},
	}

	for _, tc := range compromisedKeys {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Startup parser in earnprep refuses compromised keys.
			if _, err := earnprep.ParsePolicySigner(tc.key.String()); err == nil {
				t.Fatalf("earnprep.ParsePolicySigner(%s) unexpectedly succeeded", tc.key)
			}

			// 2. newEarnRoutes clears all grants and refuses to register any Earn routes.
			granted := map[string]bool{
				earnStateFamily.name:   true,
				earnDepositFamily.name: true,
				earnDprepFamily.name:   true,
				earnRefundsFamily.name: true,
			}
			routes := newEarnRoutes(nil, nil, Earn{
				PolicySigner: tc.key,
				Granted:      granted,
			})
			if !routes.policySignerCompromised() {
				t.Fatal("expected policySignerCompromised() == true")
			}
			if !routes.PolicySigner.IsZero() {
				t.Fatalf("expected compromised PolicySigner to be zeroed, got %s", routes.PolicySigner)
			}
			if len(routes.Granted) != 0 {
				t.Fatalf("expected Granted to be cleared, got %v", routes.Granted)
			}
			api := humachi.New(chi.NewRouter(), apiConfig())
			registerEarn(api, routes)
			if len(api.OpenAPI().Paths) != 0 {
				t.Fatalf("expected zero Earn paths registered for compromised PolicySigner, got %d", len(api.OpenAPI().Paths))
			}

			// 3. Direct calls bypassing newEarnRoutes also fail closed with 503 policy_signer_compromised.
			direct := earnRoutes{Earn: Earn{PolicySigner: tc.key}}
			if _, err := direct.earnState(context.Background(), &sessionRequest{}); err == nil {
				t.Fatal("earnState unexpectedly succeeded with compromised PolicySigner")
			} else {
				var refused *routeError
				if !errors.As(err, &refused) || refused.GetStatus() != http.StatusServiceUnavailable || refused.Detail.Code != "policy_signer_compromised" {
					t.Fatalf("earnState err = %T (%v), want 503 policy_signer_compromised", err, err)
				}
			}
			if _, err := direct.earnPolicyRotatePrepare(context.Background(), &earnPolicyRotatePrepareInput{}); err == nil {
				t.Fatal("earnPolicyRotatePrepare unexpectedly succeeded with compromised PolicySigner")
			} else {
				var refused *routeError
				if !errors.As(err, &refused) || refused.GetStatus() != http.StatusServiceUnavailable || refused.Detail.Code != "policy_signer_compromised" {
					t.Fatalf("earnPolicyRotatePrepare err = %T (%v), want 503 policy_signer_compromised", err, err)
				}
			}
			if _, err := direct.preparePolicyRefundKind(context.Background(), account, account.Settings.String()); err == nil {
				t.Fatal("preparePolicyRefundKind unexpectedly succeeded with compromised PolicySigner")
			} else {
				var refused *routeError
				if !errors.As(err, &refused) || refused.GetStatus() != http.StatusServiceUnavailable || refused.Detail.Code != "policy_signer_compromised" {
					t.Fatalf("preparePolicyRefundKind err = %T (%v), want 503 policy_signer_compromised", err, err)
				}
			}
			dprep := dprepRoutes{earnRoutes: direct}
			if _, err := dprep.resolvePolicy(context.Background(), account, depositTokenProgramID, nil); err == nil {
				t.Fatal("resolvePolicy unexpectedly succeeded with compromised PolicySigner")
			} else {
				var refused *routeError
				if !errors.As(err, &refused) || refused.GetStatus() != http.StatusServiceUnavailable || refused.Detail.Code != "policy_signer_compromised" {
					t.Fatalf("resolvePolicy err = %T (%v), want 503 policy_signer_compromised", err, err)
				}
			}
		})
	}

	// Verify the rotate endpoint is documented in OpenAPI.
	spec := OpenAPI()
	if spec.Paths[earnPolicyRotatePreparePath] == nil || spec.Paths[earnPolicyRotatePreparePath].Post == nil {
		t.Fatalf("expected %s POST endpoint in OpenAPI", earnPolicyRotatePreparePath)
	}
}

func TestEarnRotationDoesNotRemoveVault0RetiredPolicy(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	vault0PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
	earnRoutePDA, _, _ := squads.PolicyAddress(account.Settings, 2)
	earnSetupPDA, _, _ := squads.PolicyAddress(account.Settings, 3)
	seed3 := uint64(3)
	accounts := map[solana.PublicKey]testChainAccount{
		account.Settings: {
			owner:    squads.ProgramID,
			lamports: 3_000_000,
			data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
		},
		vault0PDA: {
			owner:    squads.ProgramID,
			lamports: 4_000_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, 0, routeConstraints),
		},
		earnRoutePDA: {
			owner:    squads.ProgramID,
			lamports: 4_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
		},
		earnSetupPDA: {
			owner:    squads.ProgramID,
			lamports: 3_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
		},
	}

	routes := earnRoutes{Earn: Earn{
		Chain:        newMockAccountsChain(t, accounts),
		Cluster:      Mainnet,
		PolicySigner: freshSigner,
	}}
	resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
	if err != nil {
		t.Fatalf("prepareEarnPolicyRotation: %v", err)
	}
	wantRetired := []string{earnRoutePDA.String(), earnSetupPDA.String()}
	if !slices.Equal(resp.RetiredPolicyAddresses, wantRetired) {
		t.Fatalf("RetiredPolicyAddresses = %v, want ONLY Earn Vault 1 policies %v (must NOT include Vault 0 %s)",
			resp.RetiredPolicyAddresses, wantRetired, vault0PDA)
	}
	if resp.EstimatedRefundLamports != 8_000_000 {
		t.Fatalf("EstimatedRefundLamports = %d, want 8000000 (excluding Vault 0)", resp.EstimatedRefundLamports)
	}
	for i, tx := range resp.Transactions {
		if slices.Contains(tx.RemovedPolicyAccounts, vault0PDA.String()) {
			t.Fatalf("tx[%d] attempted to remove Vault 0 policy %s", i, vault0PDA)
		}
	}
}

func TestResolveKnownPolicyRejectsWhenOtherRetiredEarnPolicyRemains(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		retired solana.PublicKey
	}{
		{name: "62JLk", retired: retiredCompromisedRouterSigner},
		{name: "BAqg", retired: retiredCompromisedLegacyAuthority},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retiredPDA, _, _ := squads.PolicyAddress(account.Settings, 1)
			freshRoutePDA, _, _ := squads.PolicyAddress(account.Settings, 2)
			freshSetupPDA, _, _ := squads.PolicyAddress(account.Settings, 3)
			seed3 := uint64(3)
			accounts := map[solana.PublicKey]testChainAccount{
				account.Settings: {
					owner:    squads.ProgramID,
					lamports: 3_000_000,
					data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
				},
				retiredPDA: {
					owner:    squads.ProgramID,
					lamports: 4_500_000,
					data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, tc.retired, earnprep.EarnVaultIndex, routeConstraints),
				},
				freshRoutePDA: {
					owner:    squads.ProgramID,
					lamports: 4_500_000,
					data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
				},
				freshSetupPDA: {
					owner:    squads.ProgramID,
					lamports: 3_500_000,
					data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
				},
			}
			dprep := dprepRoutes{earnRoutes: earnRoutes{Earn: Earn{
				Chain:        newMockAccountsChain(t, accounts),
				Cluster:      Mainnet,
				PolicySigner: freshSigner,
			}}}

			_, err := dprep.resolvePolicy(context.Background(), account, depositTokenProgramID, &dprepKnownRoute{account: freshRoutePDA, seed: 2})
			var refused *routeError
			if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "earn_policy_rotation_required" {
				t.Fatalf("resolvePolicy(known fresh route while %s policy remains) = %T (%v), want 409 earn_policy_rotation_required", tc.name, err, err)
			}

			// DB fallback in detectEarnPolicyRotation also detects both 62JLk and BAqg.
			noChain := earnRoutes{Earn: Earn{Cluster: Mainnet, PolicySigner: freshSigner}}
			gotFallback := noChain.detectEarnPolicyRotation(context.Background(), account, &RoutePolicyPair{
				Route: RoutePolicy{PolicyAccount: retiredPDA.String(), DelegatedSigners: []string{tc.retired.String()}},
			})
			if !slices.Equal(gotFallback.RetiredPolicyAddresses, []string{retiredPDA.String()}) || !gotFallback.Required {
				t.Fatalf("DB fallback for %s = %+v, want [%s] and Required", tc.name, gotFallback, retiredPDA)
			}
		})
	}
}

func TestPrepareEarnPolicyRotationRefusesSeedsBeyondScanLimit(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("seed_1000_creating_1001_1002_refused_before_signing", func(t *testing.T) {
		seed1000 := retiredPolicyScanMaxSeeds
		retired1PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed1000),
			},
			retired1PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		_, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		var refused *routeError
		if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "policy_seed_limit_exceeded" {
			t.Fatalf("prepareEarnPolicyRotation(seed=1000) = %T (%v), want 409 policy_seed_limit_exceeded", err, err)
		}
	})

	t.Run("seed_999_creating_1000_1001_refused_before_signing", func(t *testing.T) {
		seed999 := retiredPolicyScanMaxSeeds - 1
		retired1PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed999),
			},
			retired1PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		_, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		var refused *routeError
		if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "policy_seed_limit_exceeded" {
			t.Fatalf("prepareEarnPolicyRotation(seed=999 fresh pair) = %T (%v), want 409 policy_seed_limit_exceeded", err, err)
		}
	})

	t.Run("seed_999_resuming_route_creating_setup_1000_allowed", func(t *testing.T) {
		seed999 := retiredPolicyScanMaxSeeds - 1
		route999PDA, _, _ := squads.PolicyAddress(account.Settings, 999)
		setup1000PDA, _, _ := squads.PolicyAddress(account.Settings, 1000)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed999),
			},
			route999PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 999, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(resume 999->1000) failed: %v", err)
		}
		if resp.Persistence == nil || resp.Persistence.PolicySeed != "999" || resp.Persistence.SetupPolicySeed != "1000" || resp.Persistence.SetupPolicyAccount != setup1000PDA.String() {
			t.Fatalf("unexpected persistence for 999->1000 resume: %+v", resp.Persistence)
		}
	})

	t.Run("seed_1000_with_complete_pair_999_1000_only_removes_retired", func(t *testing.T) {
		seed1000 := retiredPolicyScanMaxSeeds
		retired1PDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		route999PDA, _, _ := squads.PolicyAddress(account.Settings, 999)
		setup1000PDA, _, _ := squads.PolicyAddress(account.Settings, 1000)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed1000),
			},
			retired1PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			route999PDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 999, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			setup1000PDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1000, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(complete pair at 1000) failed: %v", err)
		}
		if len(resp.Transactions) != 1 || !resp.AtomicSingleTx {
			t.Fatalf("expected 1 removal-only tx, got txs=%d atomic=%v", len(resp.Transactions), resp.AtomicSingleTx)
		}
	})
}

func TestPrepareEarnPolicyRotationRecoversOccupiedSetupSeed(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	// Fresh Earn route at seed 3, Vault 0 policy occupying seed 4, zero retired policies left.
	seed4 := uint64(4)
	route3PDA, _, _ := squads.PolicyAddress(account.Settings, 3)
	vault0Seed4PDA, _, _ := squads.PolicyAddress(account.Settings, 4)
	wantRoute5PDA, _, _ := squads.PolicyAddress(account.Settings, 5)
	wantSetup6PDA, _, _ := squads.PolicyAddress(account.Settings, 6)

	accounts := map[solana.PublicKey]testChainAccount{
		account.Settings: {
			owner:    squads.ProgramID,
			lamports: 3_000_000,
			data:     encodeTestSquadsSettings(t, account.Wallet, &seed4),
		},
		route3PDA: {
			owner:    squads.ProgramID,
			lamports: 4_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
		},
		vault0Seed4PDA: {
			owner:    squads.ProgramID,
			lamports: 3_000_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 4, freshSigner, 0, routeConstraints),
		},
	}

	routes := earnRoutes{Earn: Earn{
		Chain:        newMockAccountsChain(t, accounts),
		Cluster:      Mainnet,
		PolicySigner: freshSigner,
	}}
	resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
	if err != nil {
		t.Fatalf("prepareEarnPolicyRotation(route=3 + Vault0=4) failed: %v", err)
	}
	if len(resp.Transactions) != 2 || resp.AtomicSingleTx {
		t.Fatalf("expected 2 txs for fresh (5,6) pair, got txs=%d atomic=%v", len(resp.Transactions), resp.AtomicSingleTx)
	}
	if resp.FinalizePrepared == nil {
		t.Fatal("expected FinalizePrepared for fresh (5,6) pair")
	}
	if resp.Persistence == nil ||
		resp.Persistence.PolicyAccount != wantRoute5PDA.String() || resp.Persistence.PolicySeed != "5" ||
		resp.Persistence.SetupPolicyAccount != wantSetup6PDA.String() || resp.Persistence.SetupPolicySeed != "6" {
		t.Fatalf("expected fresh consecutive (5,6) pair, got Persistence=%+v", resp.Persistence)
	}
	for i, tx := range resp.Transactions {
		if slices.Contains(tx.RemovedPolicyAccounts, vault0Seed4PDA.String()) {
			t.Fatalf("tx[%d] must preserve Vault 0 policy at seed 4 (%s)", i, vault0Seed4PDA)
		}
	}

	// Once (5,6) are installed on-chain alongside route=3 and Vault0=4, deposit scan resolves (5,6) cleanly.
	seed6 := uint64(6)
	accounts[account.Settings] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_000_000,
		data:     encodeTestSquadsSettings(t, account.Wallet, &seed6),
	}
	accounts[wantRoute5PDA] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 4_500_000,
		data:     encodeTestSquadsProgramPolicy(t, account.Settings, 5, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
	}
	accounts[wantSetup6PDA] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_500_000,
		data:     encodeTestSquadsProgramPolicy(t, account.Settings, 6, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
	}
	dprep := dprepRoutes{earnRoutes: earnRoutes{Earn: Earn{
		Chain:        newMockAccountsChain(t, accounts),
		Cluster:      Mainnet,
		PolicySigner: freshSigner,
	}}}
	resolved, err := dprep.resolvePolicy(context.Background(), account, depositTokenProgramID, nil)
	if err != nil {
		t.Fatalf("resolvePolicy after (5,6) recovery failed: %v", err)
	}
	if resolved.account != wantRoute5PDA || resolved.seed != 5 || resolved.setupAccount == nil || *resolved.setupAccount != wantSetup6PDA || resolved.setupSeed != 6 {
		t.Fatalf("resolved policy = %+v, want (5,6)", resolved)
	}
}

func TestPrepareEarnPolicyRotationReportsActualRetiredSigners(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("baqg_only_reports_baqg_not_hardcoded_62JLk", func(t *testing.T) {
		seed1 := uint64(1)
		baqgPDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed1),
			},
			baqgPDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedLegacyAuthority, earnprep.EarnVaultIndex, routeConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(BAqg only): %v", err)
		}
		want := retiredCompromisedLegacyAuthority.String()
		if resp.RetiredSigner != want {
			t.Fatalf("RetiredSigner = %q, want actual retired signer %q", resp.RetiredSigner, want)
		}
		if !slices.Equal(resp.RetiredSigners, []string{want}) {
			t.Fatalf("RetiredSigners = %v, want [%s]", resp.RetiredSigners, want)
		}
	})

	t.Run("interim_9DAZ_pair_rotates_and_deposit_refuses_reuse", func(t *testing.T) {
		seed2 := uint64(2)
		routePDA, _, _ := squads.PolicyAddress(account.Settings, 1)
		setupPDA, _, _ := squads.PolicyAddress(account.Settings, 2)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed2),
			},
			routePDA: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedInterimRouterSigner, earnprep.EarnVaultIndex, routeConstraints),
			},
			setupPDA: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, retiredCompromisedInterimRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		_, err := dprepRoutes{earnRoutes: routes}.resolvePolicy(context.Background(), account, solana.TokenProgramID, nil)
		var refused *routeError
		if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "earn_policy_rotation_required" {
			t.Fatalf("resolvePolicy(9DAZ pair) err = %T (%v), want 409 earn_policy_rotation_required", err, err)
		}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(9DAZ pair): %v", err)
		}
		want := retiredCompromisedInterimRouterSigner.String()
		if !slices.Equal(resp.RetiredSigners, []string{want}) {
			t.Fatalf("RetiredSigners = %v, want [%s]", resp.RetiredSigners, want)
		}
		if !slices.Equal(resp.RetiredPolicyAddresses, []string{routePDA.String(), setupPDA.String()}) {
			t.Fatalf("RetiredPolicyAddresses = %v, want route and setup", resp.RetiredPolicyAddresses)
		}
		if resp.NewPolicySigner != freshSigner.String() {
			t.Fatalf("NewPolicySigner = %s, want %s", resp.NewPolicySigner, freshSigner)
		}
	})

	t.Run("both_62JLk_and_baqg_reported", func(t *testing.T) {
		seed2 := uint64(2)
		pda1, _, _ := squads.PolicyAddress(account.Settings, 1)
		pda2, _, _ := squads.PolicyAddress(account.Settings, 2)
		accounts := map[solana.PublicKey]testChainAccount{
			account.Settings: {
				owner:    squads.ProgramID,
				lamports: 3_000_000,
				data:     encodeTestSquadsSettings(t, account.Wallet, &seed2),
			},
			pda1: {
				owner:    squads.ProgramID,
				lamports: 4_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 1, retiredCompromisedLegacyAuthority, earnprep.EarnVaultIndex, routeConstraints),
			},
			pda2: {
				owner:    squads.ProgramID,
				lamports: 3_500_000,
				data:     encodeTestSquadsProgramPolicy(t, account.Settings, 2, retiredCompromisedRouterSigner, earnprep.EarnVaultIndex, setupConstraints),
			},
		}
		routes := earnRoutes{Earn: Earn{
			Chain:        newMockAccountsChain(t, accounts),
			Cluster:      Mainnet,
			PolicySigner: freshSigner,
		}}
		resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
		if err != nil {
			t.Fatalf("prepareEarnPolicyRotation(both): %v", err)
		}
		want := []string{retiredCompromisedLegacyAuthority.String(), retiredCompromisedRouterSigner.String()}
		if resp.RetiredSigner != want[0] || !slices.Equal(resp.RetiredSigners, want) {
			t.Fatalf("RetiredSigner=%q RetiredSigners=%v, want primary=%q list=%v", resp.RetiredSigner, resp.RetiredSigners, want[0], want)
		}
	})
}

// A rotation interrupted after its first transaction (new route created and
// retired policies removed) but before setup_finalize leaves nothing retired
// on chain, yet deposits still lack a setup policy. earn-state must keep
// reporting the rotation as required, and rotate/prepare must return only the
// missing setup transaction for the existing route.
func TestPartialRotationStaysRequiredUntilSetupLands(t *testing.T) {
	account := testEarnAccount(t)
	freshSigner := solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

	routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}

	// Retired pair at seeds 1-2 was removed by the atomic route tx, which
	// created the fresh route at seed 3; setup_finalize (seed 4) never landed.
	seed3 := uint64(3)
	route3PDA, _, _ := squads.PolicyAddress(account.Settings, 3)
	setup4PDA, _, _ := squads.PolicyAddress(account.Settings, 4)
	accounts := map[solana.PublicKey]testChainAccount{
		account.Settings: {
			owner:    squads.ProgramID,
			lamports: 3_000_000,
			data:     encodeTestSquadsSettings(t, account.Wallet, &seed3),
		},
		route3PDA: {
			owner:    squads.ProgramID,
			lamports: 4_500_000,
			data:     encodeTestSquadsProgramPolicy(t, account.Settings, 3, freshSigner, earnprep.EarnVaultIndex, routeConstraints),
		},
	}
	routes := earnRoutes{Earn: Earn{
		Chain:        newMockAccountsChain(t, accounts),
		Cluster:      Mainnet,
		PolicySigner: freshSigner,
	}}

	partial := routes.detectEarnPolicyRotation(context.Background(), account, nil)
	if !partial.Required || len(partial.RetiredPolicyAddresses) != 0 {
		t.Fatalf("partial rotation status = %+v, want Required with no retired addresses", partial)
	}

	resp, err := routes.prepareEarnPolicyRotation(context.Background(), account, "")
	if err != nil {
		t.Fatalf("prepareEarnPolicyRotation(partial) failed: %v", err)
	}
	if len(resp.Transactions) != 1 || resp.Transactions[0].Stage != "setup_finalize" {
		t.Fatalf("expected only the missing setup_finalize tx, got %+v", resp.Transactions)
	}
	if created := resp.Transactions[0].CreatedPolicyAccount; created == nil || *created != setup4PDA.String() {
		t.Fatalf("setup tx creates %v, want %s", created, setup4PDA)
	}
	if resp.Persistence == nil || resp.Persistence.PolicyAccount != route3PDA.String() || resp.Persistence.SetupPolicyAccount != setup4PDA.String() {
		t.Fatalf("expected persistence for (3,4) pair, got %+v", resp.Persistence)
	}

	// Once setup lands, nothing is owed and prepare refuses with 409.
	seed4 := uint64(4)
	accounts[account.Settings] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_000_000,
		data:     encodeTestSquadsSettings(t, account.Wallet, &seed4),
	}
	accounts[setup4PDA] = testChainAccount{
		owner:    squads.ProgramID,
		lamports: 3_500_000,
		data:     encodeTestSquadsProgramPolicy(t, account.Settings, 4, freshSigner, earnprep.EarnVaultIndex, setupConstraints),
	}
	done := earnRoutes{Earn: Earn{
		Chain:        newMockAccountsChain(t, accounts),
		Cluster:      Mainnet,
		PolicySigner: freshSigner,
	}}
	if status := done.detectEarnPolicyRotation(context.Background(), account, nil); status.Required {
		t.Fatalf("completed rotation status = %+v, want not required", status)
	}
	_, err = done.prepareEarnPolicyRotation(context.Background(), account, "")
	var refused *routeError
	if !errors.As(err, &refused) || refused.GetStatus() != http.StatusConflict || refused.Detail.Code != "policy_rotation_not_required" {
		t.Fatalf("prepare after completion = %T (%v), want 409 policy_rotation_not_required", err, err)
	}
}
