package referral

import (
	"context"
	"crypto/sha256"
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

	// A fee increase without a corresponding vault value increase must still be held.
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
	// Force vault value non-increasing (valAfter == valBefore) so fee is not isolated above HWM.
	binary.LittleEndian.PutUint64(withFee[216:], binary.LittleEndian.Uint64(withFee[208:]))
	badFeeExec := e
	badFeeExec.Logs = append([]string(nil), e.Logs...)
	badFeeExec.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(withFee)
	if _, err := decodeFeeEvent(badFeeExec, point, treasury); err == nil {
		t.Fatal("withdraw_strategy with fee increase and non-rising vault value accepted")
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

func TestFeeReceiptFinalizedWithdrawStrategyAssessedFeeWire(t *testing.T) {
	sig := solana.MustSignatureFromBase58("2nrhXt2B8xx4VtWfsj1YPfW6TggrA52zDdAbYJ3gj1dHJ9poauCMb5AqjYZDz6vdajfSSvNaN6tDor1386CTLhAh")
	e := loadFeeExecutionFixture(t, "testdata/fee-withdraw-strategy-assessed-475176164.json", sig)
	point := FeePoint{Signature: sig.String(), Slot: 475176164, Index: 71, At: *e.BlockTime}
	treasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	event, err := decodeFeeEvent(e, point, treasury)
	if err != nil || event.kind != "strategy" || event.fee != 73 || event.supplyBefore != 215087863 || event.supplyAfter != 215087936 || event.minted != 0 || event.burned != 0 {
		t.Fatalf("assessed withdraw_strategy: %+v %v", event, err)
	}

	// A fee assessment without rising high-water mark must still fail closed.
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
	flatHWM := append([]byte(nil), raw...)
	copy(flatHWM[256:272], flatHWM[240:256])
	badHWMExec := e
	badHWMExec.Logs = append([]string(nil), e.Logs...)
	badHWMExec.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(flatHWM)
	if _, err := decodeFeeEvent(badHWMExec, point, treasury); err == nil {
		t.Fatal("withdraw_strategy fee assessment without rising HWM accepted")
	}
}

func TestFeeReceiptFinalizedRoundedSingleShareHWMWire(t *testing.T) {
	sig := solana.MustSignatureFromBase58("VhyxNU7Hkrnv9Jfb6STJDgdzB8nSnuy3FgyozDmVssNh5dtj6XT8q59ZNZ3EUZ5gp8C6RtCf4EG1WbeWrJUdGKe")
	e := loadFeeExecutionFixture(t, "testdata/fee-nav-rounded-hwm-479060229.json", sig)
	point := FeePoint{Signature: sig.String(), Slot: 479060229, Index: 1, At: *e.BlockTime}
	treasury, err := feeTreasury()
	if err != nil {
		t.Fatal(err)
	}
	event, err := decodeFeeEvent(e, point, treasury)
	if err != nil || event.kind != "strategy" || event.fee != 1 || event.supplyBefore != 80811983 || event.supplyAfter != 80811984 || event.minted != 0 || event.burned != 0 {
		t.Fatalf("rounded single-share NAV assessment: %+v %v", event, err)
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
	mutate := func(fn func(b []byte)) chain.Execution {
		buf := append([]byte(nil), raw...)
		fn(buf)
		out := e
		out.Logs = append([]string(nil), e.Logs...)
		out.Logs[eventIx] = "Program data: " + base64.StdEncoding.EncodeToString(buf)
		return out
	}

	// Flat HWM with >1 assessed LP share must still fail closed.
	if _, err := decodeFeeEvent(mutate(func(b []byte) {
		binary.LittleEndian.PutUint64(b[232:], 80811985)
	}), point, treasury); err == nil {
		t.Fatal("flat HWM with multi-share fee accepted")
	}

	// Flat HWM when pre-fee share price did not exceed hwmBefore must fail closed.
	if _, err := decodeFeeEvent(mutate(func(b []byte) {
		hwm := binary.LittleEndian.Uint64(b[240:]) + 50_000_000
		binary.LittleEndian.PutUint64(b[240:], hwm)
		binary.LittleEndian.PutUint64(b[256:], hwm)
	}), point, treasury); err == nil {
		t.Fatal("flat HWM below pre-fee price accepted")
	}

	// Flat HWM when post-fee share price still exceeds hwmBefore must fail closed.
	if _, err := decodeFeeEvent(mutate(func(b []byte) {
		binary.LittleEndian.PutUint64(b[216:], binary.LittleEndian.Uint64(b[216:])+1000)
	}), point, treasury); err == nil {
		t.Fatal("flat HWM despite post-fee price exceeding HWM accepted")
	}

	// Decreasing HWM must still fail closed.
	if _, err := decodeFeeEvent(mutate(func(b []byte) {
		binary.LittleEndian.PutUint64(b[256:], binary.LittleEndian.Uint64(b[240:])-1)
	}), point, treasury); err == nil {
		t.Fatal("decreasing HWM accepted")
	}

	// Non-rising vault value must still fail closed.
	if _, err := decodeFeeEvent(mutate(func(b []byte) {
		binary.LittleEndian.PutUint64(b[216:], binary.LittleEndian.Uint64(b[208:]))
	}), point, treasury); err == nil {
		t.Fatal("non-rising vault value with flat HWM accepted")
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

	// Multi-day catch-up (>2,000 signatures) recovers within the adaptive 16-page budget.
	oldHead, withinBudget := makeSigs(2500, 100, 2000)
	events, _, head, err := feeRange(context.Background(), serve(t, withinBudget), 100, 2000, oldHead.String())
	if err != nil || len(events) != 0 || head != withinBudget[0]["signature"] {
		t.Fatalf("within budget: events=%d head=%s err=%v", len(events), head, err)
	}

	// Exceeding the adaptive 16-page budget still fails closed.
	oldHead, overBudget := makeSigs(feeHistoryCapacity(), 100, 10000)
	if _, _, _, err := feeRange(context.Background(), serve(t, overBudget), 100, 10000, oldHead.String()); err == nil || !strings.Contains(err.Error(), "vault history page limit") {
		t.Fatalf("over budget err = %v, want vault history page limit", err)
	}
}

func TestFeeRangeSelectiveBlockFetch(t *testing.T) {
	zeroFeeSig := solana.MustSignatureFromBase58("S5Lr83P3oV4saGyk6AzkNRbEahKTMTo1UZ2epEYLw57k4ekWse8ST6VVdcaEFgwtSQ8Uz3czoYc1EfhH5oATFSA")
	assessedSig := solana.MustSignatureFromBase58("2nrhXt2B8xx4VtWfsj1YPfW6TggrA52zDdAbYJ3gj1dHJ9poauCMb5AqjYZDz6vdajfSSvNaN6tDor1386CTLhAh")
	oldHead := solana.Signature{9: 1}
	zeroFeeFixture, err := os.ReadFile("testdata/fee-withdraw-strategy-475092329.json")
	if err != nil {
		t.Fatal(err)
	}
	assessedFixture, err := os.ReadFile("testdata/fee-withdraw-strategy-assessed-475176164.json")
	if err != nil {
		t.Fatal(err)
	}
	txBySig := map[string]json.RawMessage{
		zeroFeeSig.String():  zeroFeeFixture,
		assessedSig.String(): assessedFixture,
	}
	var blockSlots []uint64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if len(raw) > 0 && raw[0] == '[' {
			var batch []struct {
				ID     json.RawMessage   `json:"id"`
				Method string            `json:"method"`
				Params []json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(raw, &batch); err != nil {
				t.Fatal(err)
			}
			resp := make([]map[string]any, len(batch))
			for i, req := range batch {
				var sig string
				_ = json.Unmarshal(req.Params[0], &sig)
				resp[i] = map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": txBySig[sig]}
			}
			json.NewEncoder(w).Encode(resp)
			return
		}
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		switch req.Method {
		case "getFirstAvailableBlock":
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": 1})
		case "getSignaturesForAddress":
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": []map[string]any{
				{"signature": assessedSig.String(), "slot": 475176164, "err": nil},
				{"signature": zeroFeeSig.String(), "slot": 475092329, "err": nil},
				{"signature": oldHead.String(), "slot": 475000000, "err": nil},
			}})
		case "getBlock":
			var slot uint64
			_ = json.Unmarshal(req.Params[0], &slot)
			blockSlots = append(blockSlots, slot)
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"blockTime":  1795916517,
				"signatures": []string{solana.Signature{7: 1}.String(), assessedSig.String()},
			}})
		default:
			t.Fatalf("unexpected RPC method %s", req.Method)
		}
	}))
	defer server.Close()
	c, err := chain.New(server.URL, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	events, blocks, head, err := feeRange(context.Background(), c, 475000000, 475176200, oldHead.String())
	if err != nil {
		t.Fatalf("feeRange: %v", err)
	}
	if head != assessedSig.String() || len(events) != 2 {
		t.Fatalf("unexpected range result: head=%s events=%+v", head, events)
	}
	if len(blockSlots) != 1 || blockSlots[0] != 475176164 || len(blocks) != 1 {
		t.Fatalf("expected getBlock only for assessed slot 475176164, got slots=%v blocks=%v", blockSlots, blocks)
	}
	if events[0].Slot != 475092329 || events[0].fee != 0 || events[1].Slot != 475176164 || events[1].fee != 73 || events[1].Index != 1 {
		t.Fatalf("unexpected ordered events: %+v", events)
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

func TestFeeReceiptDualEpochAndLiveVaultEnforcement(t *testing.T) {
	currentTreasury, err := feeTreasuryFor(feeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	legacyTreasury, err := feeTreasuryFor(legacyFeeAdmin)
	if err != nil {
		t.Fatal(err)
	}

	buildHarvestExec := func(admin, treasury, ownerInTokenBal solana.PublicKey, amount uint64) (chain.Execution, FeePoint) {
		sig := solana.Signature{42}
		ixDisc := sha256.Sum256([]byte("global:harvest_fee"))
		evDisc := sha256.Sum256([]byte("event:HarvestFeeEvent"))
		payload := make([]byte, 192)
		copy(payload[:8], evDisc[:8])
		copy(payload[40:72], earnmax.Vault[:])
		copy(payload[104:136], admin[:])
		binary.LittleEndian.PutUint64(payload[168:], amount)

		mintData := make([]byte, 9)
		mintData[0] = 7
		binary.LittleEndian.PutUint64(mintData[1:], amount)

		// Keys layout matching harvest_fee account positions:
		// 0: voltr.ProgramID, 1: payer, 2: manager, 3: admin (ix pos 2),
		// 4: protocolTreasury, 5: protocol, 6: vault (ix pos 5),
		// 7: lpMint (ix pos 6), 8: mintAuth, 9: managerATA, 10: adminATA (ix pos 9),
		// 11: protocolATA, 12: TokenProgramID (ix pos 11)
		keys := []solana.PublicKey{
			voltr.ProgramID,
			solana.PublicKey{1},
			solana.PublicKey{2},
			admin,
			solana.PublicKey{4},
			solana.PublicKey{5},
			earnmax.Vault,
			earnmax.LPMint,
			solana.PublicKey{8},
			solana.PublicKey{9},
			treasury,
			solana.PublicKey{11},
			solana.TokenProgramID,
		}
		exec := chain.Execution{
			Receipt: chain.Receipt{
				Slot: 500,
				Keys: keys,
				Logs: []string{
					"Program " + voltr.ProgramID.String() + " invoke [1]",
					"Program " + solana.TokenProgramID.String() + " invoke [2]",
					"Program " + solana.TokenProgramID.String() + " success",
					"Program data: " + base64.StdEncoding.EncodeToString(payload),
					"Program " + voltr.ProgramID.String() + " success",
				},
				Pre: map[solana.PublicKey]chain.TokenBalance{
					treasury: {Program: solana.TokenProgramID, Mint: earnmax.LPMint, Owner: ownerInTokenBal, Amount: 10},
				},
				Post: map[solana.PublicKey]chain.TokenBalance{
					treasury: {Program: solana.TokenProgramID, Mint: earnmax.LPMint, Owner: ownerInTokenBal, Amount: 10 + amount},
				},
			},
			Transaction: &solana.Transaction{
				Signatures: []solana.Signature{sig},
				Message: solana.Message{
					Instructions: []solana.CompiledInstruction{{
						ProgramIDIndex: 0,
						Accounts:       []uint16{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
						Data:           ixDisc[:8],
					}},
				},
			},
			Inner: []rpc.InnerInstruction{{
				Index: 0,
				Instructions: []rpc.CompiledInstruction{{
					ProgramIDIndex: 12,
					Accounts:       []uint16{7, 10, 8},
					Data:           mintData,
					StackHeight:    2,
				}},
			}},
		}
		return exec, FeePoint{Signature: sig.String(), Slot: 500}
	}

	// Historical pre-rotation BAqg receipt is accepted.
	legacyExec, point := buildHarvestExec(legacyFeeAdmin, legacyTreasury, legacyFeeAdmin, 55)
	ev, err := decodeFeeEvent(legacyExec, point, currentTreasury)
	if err != nil || ev.kind != "harvest" || ev.minted != 55 || ev.treasury != legacyTreasury {
		t.Fatalf("historical legacy BAqg harvest receipt rejected: ev=%+v err=%v", ev, err)
	}

	// New post-rotation J4dw receipt is accepted.
	currentExec, point := buildHarvestExec(feeAdmin, currentTreasury, feeAdmin, 77)
	ev, err = decodeFeeEvent(currentExec, point, currentTreasury)
	if err != nil || ev.kind != "harvest" || ev.minted != 77 || ev.treasury != currentTreasury {
		t.Fatalf("current J4dw harvest receipt rejected: ev=%+v err=%v", ev, err)
	}

	// Cross-epoch mismatch (new J4dw admin paired with legacy BAqg treasury) must fail closed.
	mixedExec, point := buildHarvestExec(feeAdmin, legacyTreasury, legacyFeeAdmin, 55)
	if _, err := decodeFeeEvent(mixedExec, point, currentTreasury); err == nil {
		t.Fatal("cross-epoch admin/treasury mismatch was accepted")
	}

	// Live vault certification (fee_scan.go) MUST enforce J4dw only and reject legacy BAqg.
	makeVaultAndMint := func(admin solana.PublicKey) (*chain.Account, *chain.Account) {
		vault := &chain.Account{Key: earnmax.Vault, Owner: voltr.ProgramID, Lamports: 1, Data: make([]byte, voltr.VaultSize)}
		copy(vault.Data, voltr.VaultDiscriminator[:])
		copy(vault.Data[104:], earnmax.AssetMint[:])
		copy(vault.Data[272:], earnmax.LPMint[:])
		copy(vault.Data[400:], admin[:])
		binary.LittleEndian.PutUint16(vault.Data[514:], 1500)
		binary.LittleEndian.PutUint16(vault.Data[522:], 40)

		auth, _, err := solana.FindProgramAddress([][]byte{[]byte("vault_lp_mint_auth"), earnmax.Vault[:]}, voltr.ProgramID)
		if err != nil {
			t.Fatal(err)
		}
		mint := &chain.Account{Key: earnmax.LPMint, Owner: solana.TokenProgramID, Lamports: 1, Data: make([]byte, 82)}
		mint.Data[0] = 1
		copy(mint.Data[4:], auth[:])
		mint.Data[45] = 1
		return vault, mint
	}

	liveVault, liveMint := makeVaultAndMint(feeAdmin)
	if _, err := certifiedFeeInventory(liveVault, liveMint); err != nil {
		t.Fatalf("live vault with J4dw admin rejected: %v", err)
	}
	legacyVault, liveMint := makeVaultAndMint(legacyFeeAdmin)
	if _, err := certifiedFeeInventory(legacyVault, liveMint); err == nil {
		t.Fatal("live vault with legacy BAqg admin was accepted")
	}
}
