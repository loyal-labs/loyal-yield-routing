package backyard

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/solana-foundation/solana-go/v2"
)

// The cluster lists the reserve supply vault in the renewal's token balances
// with equal sides; only a moved amount is a fault.
func TestFinalizedRolloverToleratesUnchangedTokenRowsAndRefusesMovedOnes(t *testing.T) {
	t.Parallel()
	m := RouteManifest{vault: rwa, delegate: testBackyardDelegatePub}
	route, err := rwa.route(autoAUTOWYLDSLane)
	if err != nil {
		t.Fatal(err)
	}
	h1, h2 := sha256.Sum256([]byte("policy")), sha256.Sum256([]byte("blockhash"))
	r := KaminoTermRolloverRequest{RouteLane: autoAUTOWYLDSLane, Reason: termRenewReason, Policy: solana.PublicKeyFromBytes(h1[:]).String(),
		RecentBlockhash: solana.PublicKeyFromBytes(h2[:]).String(), LastValidBlockHeight: 1, PriorSlotEndUnix: 1794529992, MaximumFeeLamports: 20000}
	message, err := m.compileKaminoTermRolloverMessage(r)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeV1Message(message)
	if err != nil {
		t.Fatal(err)
	}
	supply, tokenProgram := solana.PublicKey(kaminoKey(route.DebtLiquiditySupply)), solana.PublicKey(kaminoKey(route.DebtTokenProgram))
	supplyIndex := -1
	for i, key := range decoded.AccountKeys {
		if key == supply {
			supplyIndex = i
		}
	}
	if supplyIndex < 0 {
		t.Fatal("renew message does not list the reserve supply")
	}
	signature := make([]byte, 64)
	for i := range signature {
		signature[i] = byte(i + 1)
	}
	wire := signedWire(message, signature)
	var op PersistedOperation
	op.Decision = Decision{Action: KaminoTermRollover, StrategyKey: autoAUTOWYLDSLane, Reason: termRenewReason, IdempotencyKey: "k"}
	op.SignedWire, op.SignedWireSHA256, op.TransactionSignature = wire, sha256Bytes(wire), encodeBase58(signature)
	op.RecentBlockhash, op.LastValidBlockHeight, op.ConfirmedSlot = r.RecentBlockhash, r.LastValidBlockHeight, 478989858
	lamports := make([]uint64, len(decoded.AccountKeys))
	for i := range lamports {
		lamports[i] = 1_000_000_000
	}
	postLamports := append([]uint64(nil), lamports...)
	postLamports[0] -= 10000
	row := func(amount string) map[string]any {
		return map[string]any{"accountIndex": supplyIndex, "mint": route.Kamino.DebtMint, "owner": route.Kamino.DebtReserve, "programId": tokenProgram.String(),
			"uiTokenAmount": map[string]any{"amount": amount, "decimals": 6, "uiAmountString": amount}}
	}
	run := func(preAmount, postAmount string) error {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			body, _ := io.ReadAll(req.Body)
			var call struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(body, &call)
			if call.Method != "getTransaction" {
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "error": map[string]any{"code": -32000, "message": "accounts unavailable"}})
				return
			}
			meta := map[string]any{"err": nil, "fee": 10000, "preBalances": lamports, "postBalances": postLamports,
				"preTokenBalances": []any{row(preAmount)}, "postTokenBalances": []any{row(postAmount)},
				"logMessages": []string{}, "innerInstructions": []any{}, "loadedAddresses": map[string]any{"writable": []string{}, "readonly": []string{}}}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": map[string]any{"slot": 478989858, "blockTime": 1796794594,
				"transaction": []string{base64.StdEncoding.EncodeToString(wire), "base64"}, "meta": meta}})
		}))
		defer server.Close()
		c, err := chain.New(server.URL, 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.observeFinalizedKaminoTermRollover(context.Background(), c, r, op)
		return err
	}
	var fault rolloverReceiptFault
	if err := run("1513183844223", "1513183844223"); errors.As(err, &fault) {
		t.Fatalf("unchanged token row faulted: %v", err)
	}
	if err := run("1513183844223", "1513183844222"); !errors.As(err, &fault) {
		t.Fatalf("moved token row was not refused: %v", err)
	}
}
