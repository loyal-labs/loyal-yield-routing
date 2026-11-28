package referral

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/voltr"
)

func loadFeeExecutionFixture(t *testing.T, fixturePath string, sig solana.Signature) chain.Execution {
	t.Helper()
	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "getTransaction" {
			t.Error("unexpected RPC request")
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(fixture)})
	}))
	defer server.Close()
	c, err := chain.New(server.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Execution(context.Background(), sig, rpc.CommitmentFinalized)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestFeeReceiptFinalizedNAVWire(t *testing.T) {
	sig := solana.MustSignatureFromBase58("pFTyRHueuVM41inJoKttMGNYj6aGB2Y7NRu5qGgATyXrbCG8KTHK2Kj1jQW3Pg6PbGicabxBZJmnCPWnJxBgZHE")
	e := loadFeeExecutionFixture(t, "testdata/fee-nav-471419563.json", sig)
	point := FeePoint{Signature: sig.String(), Slot: 471419563, Index: 202, At: *e.BlockTime}
	treasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	event, err := decodeFeeEvent(e, point, treasury)
	if err != nil || event.kind != "strategy" || event.fee != 0 || event.supplyBefore != 210456986 {
		t.Fatalf("finalized NAV: %+v %v", event, err)
	}
	var eventIx int
	for i, line := range e.Logs {
		if strings.HasPrefix(line, "Program data: ") {
			eventIx = i
			break
		}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.Logs[eventIx], "Program data: "))
	if err != nil {
		t.Fatal(err)
	}
	// A synthetic isolated assessment changes the effective supply and HWM on
	// the same real deployed wire. A forged/corrupted event frame stays held.
	binary.LittleEndian.PutUint64(raw[232:], 210457086)
	binary.LittleEndian.PutUint64(raw[256:], binary.LittleEndian.Uint64(raw[240:])+5)
	e.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(raw)
	event, err = decodeFeeEvent(e, point, treasury)
	if err != nil || event.fee != 100 {
		t.Fatalf("isolated assessment: %+v %v", event, err)
	}
	e.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(raw[:49])
	if _, err := decodeFeeEvent(e, point, treasury); err == nil {
		t.Fatal("truncated event accepted")
	}
}

func TestFeeReceiptFinalizedWithdrawStrategyWire(t *testing.T) {
	sig := solana.MustSignatureFromBase58("S5Lr83P3oV4saGyk6AzkNRbEahKTMTo1UZ2epEYLw57k4ekWse8ST6VVdcaEFgwtSQ8Uz3czoYc1EfhH5oATFSA")
	e := loadFeeExecutionFixture(t, "testdata/fee-withdraw-strategy-475092329.json", sig)
	point := FeePoint{Signature: sig.String(), Slot: 475092329, Index: 68, At: *e.BlockTime}
	treasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	event, err := decodeFeeEvent(e, point, treasury)
	if err != nil || event.kind != "strategy" || event.fee != 0 || event.supplyBefore != 215085214 || event.supplyAfter != 215085214 {
		t.Fatalf("finalized withdraw_strategy: %+v %v", event, err)
	}

	// Verify account-position parity with internal/programs/voltr builders.
	accounts := voltr.StrategyAccounts{Vault: earnmax.Vault, LPMint: earnmax.LPMint}
	depositMetas := voltr.DepositStrategy(accounts, 0, nil, nil).Accounts()
	withdrawMetas := voltr.WithdrawStrategy(accounts, 0, nil, nil).Accounts()
	if depositMetas[2].PublicKey != earnmax.Vault || depositMetas[9].PublicKey != earnmax.LPMint {
		t.Fatalf("deposit_strategy builder layout drifted")
	}
	if withdrawMetas[2].PublicKey != earnmax.Vault || withdrawMetas[10].PublicKey != earnmax.LPMint {
		t.Fatalf("withdraw_strategy builder layout drifted")
	}

	// Non-zero capital withdrawal with a fee increase must still be held.
	var eventIx int
	for i, line := range e.Logs {
		if strings.HasPrefix(line, "Program data: ") {
			eventIx = i
			break
		}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.Logs[eventIx], "Program data: "))
	if err != nil {
		t.Fatal(err)
	}
	withFee := append([]byte(nil), raw...)
	binary.LittleEndian.PutUint64(withFee[232:], 215085314)
	binary.LittleEndian.PutUint64(withFee[256:], binary.LittleEndian.Uint64(withFee[240:])+5)
	badFeeExec := e
	badFeeExec.Logs = append([]string(nil), e.Logs...)
	badFeeExec.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(withFee)
	if _, err := decodeFeeEvent(badFeeExec, point, treasury); err == nil {
		t.Fatal("non-zero withdraw_strategy with fee increase accepted")
	}

	// Wrong LP mint at withdraw_strategy account 10 must be rejected.
	badMintExec := e
	badMintExec.Keys = append([]solana.PublicKey(nil), e.Keys...)
	for i, k := range badMintExec.Keys {
		if k == earnmax.LPMint {
			badMintExec.Keys[i] = solana.SystemProgramID
		}
	}
	if _, err := decodeFeeEvent(badMintExec, point, treasury); err == nil {
		t.Fatal("withdraw_strategy with mismatched LP mint accepted")
	}
}

func TestFeeRangeHistoryPageBudget(t *testing.T) {
	makeSigs := func(n int, from, to uint64) (oldHead solana.Signature, all []map[string]any) {
		oldHead = solana.Signature{8: 1}
		for i := range n {
			var sig solana.Signature
			binary.LittleEndian.PutUint64(sig[:], uint64(i+1))
			// Mark rows failed so feeRange tests pagination without needing getTransaction/getBlock fixtures.
			all = append(all, map[string]any{
				"signature": sig.String(),
				"slot":      to - uint64(i/4),
				"err":       map[string]any{"InstructionError": []any{0, "Custom"}},
			})
		}
		all = append(all, map[string]any{
			"signature": oldHead.String(),
			"slot":      from,
			"err":       nil,
		})
		return oldHead, all
	}
	serve := func(t *testing.T, all []map[string]any) *chain.Client {
		t.Helper()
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
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": 1})
			case "getSignaturesForAddress":
				var opts struct {
					Limit  int    `json:"limit"`
					Before string `json:"before"`
				}
				if len(req.Params) > 1 {
					_ = json.Unmarshal(req.Params[1], &opts)
				}
				start := 0
				if opts.Before != "" {
					for i, row := range all {
						if row["signature"] == opts.Before {
							start = i + 1
							break
						}
					}
				}
				end := min(start+opts.Limit, len(all))
				json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": all[start:end]})
			default:
				t.Fatalf("unexpected RPC method %s", req.Method)
			}
		}))
		t.Cleanup(server.Close)
		c, err := chain.New(server.URL, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// More than the old 4-page (256-signature) window now recovers within the 16-page budget.
	oldHead, withinBudget := makeSigs(5*feeHistoryPageSize, 100, 500)
	events, _, head, err := feeRange(context.Background(), serve(t, withinBudget), 100, 500, oldHead.String())
	if err != nil || len(events) != 0 || head != withinBudget[0]["signature"] {
		t.Fatalf("within budget: events=%d head=%s err=%v", len(events), head, err)
	}

	// Exceeding the 16-page budget still fails closed.
	oldHead, overBudget := makeSigs(feeHistoryMaxPages*feeHistoryPageSize, 100, 2000)
	if _, _, _, err := feeRange(context.Background(), serve(t, overBudget), 100, 2000, oldHead.String()); err == nil || !strings.Contains(err.Error(), "vault history page limit") {
		t.Fatalf("over budget err = %v, want vault history page limit", err)
	}
}

func TestFeeHarvestRequiresActualTreasuryMint(t *testing.T) {
	treasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	mint := make([]byte, 9)
	mint[0] = 7
	binary.LittleEndian.PutUint64(mint[1:], 35)
	token := chain.TokenBalance{Program: solana.TokenProgramID, Mint: earnmax.LPMint, Owner: feeAdmin, Amount: 35}
	e := chain.Execution{Receipt: chain.Receipt{Keys: []solana.PublicKey{earnmax.LPMint, treasury}, Post: map[solana.PublicKey]chain.TokenBalance{treasury: token}}}
	calls := []feeCall{{program: solana.TokenProgramID, accounts: []uint16{0, 1}, data: mint}}
	if err := verifyFeeMint(e, calls, treasury, 35); err != nil {
		t.Fatal(err)
	}
	if err := verifyFeeMint(e, nil, treasury, 35); err == nil {
		t.Fatal("receipt without a mint accepted")
	}
	token.Amount = 34
	e.Post[treasury] = token
	if err := verifyFeeMint(e, calls, treasury, 35); err == nil {
		t.Fatal("short treasury credit accepted")
	}
}

func TestFeeReceiptIgnoresUnrelatedWritableVaultReference(t *testing.T) {
	sig := solana.Signature{1}
	program := solana.SystemProgramID
	e := chain.Execution{Receipt: chain.Receipt{Slot: 5, Keys: []solana.PublicKey{program, earnmax.Vault},
		Logs: []string{"Program " + program.String() + " invoke [1]", "Program " + program.String() + " success"}},
		Transaction: &solana.Transaction{Signatures: []solana.Signature{sig}, Message: solana.Message{
			Instructions: []solana.CompiledInstruction{{ProgramIDIndex: 0, Accounts: []uint16{1}}}}}}
	out, err := decodeFeeEvent(e, FeePoint{Signature: sig.String(), Slot: 5}, solana.PublicKey{})
	if err != nil || out.kind != "unrelated" {
		t.Fatalf("unrelated wallet reference = %+v, %v", out, err)
	}
}
