package fleet

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

func TestPrepareSameMintRefreshesExtraSourceDepositReserveAndCompilesV0(t *testing.T) {
	vault := testIdentity(4)
	settings := testIdentity(15)
	signerKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{42}, ed25519.SeedSize))
	signer := solana.PublicKeyFromBytes(signerKey.Public().(ed25519.PublicKey)).String()
	policy := testIdentity(5)
	source := ReserveIdentity{Address: testIdentity(1), Market: testIdentity(40), Mint: USDCMint}
	extraUSDT := ReserveIdentity{Address: testIdentity(9), Market: testIdentity(40), Mint: USDTMint}
	target := ReserveIdentity{Address: testIdentity(2), Market: testIdentity(41), Mint: USDCMint}
	extraPyth := testIdentity(111)
	extraScope := testIdentity(112)
	const amount, rent = uint64(2_407_103_013), uint64(23_942_400)

	held := map[string]chain.Account{}
	makeReserve := func(id ReserveIdentity, seed byte, pyth, scope string) decodedRoutePosition {
		account := reserveFixture(id, 10_000_000_000_000, 10_000_000_000_000)
		fixtureKey(t, account.Data, 408, tokenProgram)
		fixtureKey(t, account.Data, 2560, testIdentity(seed))
		fixtureKey(t, account.Data, 160, testIdentity(seed+1))
		fixtureKey(t, account.Data, 2600, testIdentity(seed+2))
		if pyth != "" {
			fixtureKey(t, account.Data, 4856+368, pyth)
		}
		if scope != "" {
			fixtureKey(t, account.Data, 4856+256, scope)
		}
		binary.LittleEndian.PutUint64(account.Data[2592:2600], 20_000_000_000_000)
		held[id.Address] = account
		decoded, err := decodeRouteReserve(&account, vault)
		if err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	sourcePos := makeReserve(source, 90, "", "")
	targetPos := makeReserve(target, 94, "", "")
	_ = makeReserve(extraUSDT, 98, extraPyth, extraScope)

	// Source Main Market obligation holds USDT dust in slot 0 and USDC in slot 1 (vault 14509 shape).
	sourceOb := fixtureAccount(sourcePos.Obligation, kamino.ProgramID.String(), rent, make([]byte, kamino.ObligationSize))
	copy(sourceOb.Data, kamino.ObligationDiscriminator[:])
	fixtureKey(t, sourceOb.Data, 32, source.Market)
	fixtureKey(t, sourceOb.Data, 64, vault)
	fixtureKey(t, sourceOb.Data, 96, extraUSDT.Address)
	binary.LittleEndian.PutUint64(sourceOb.Data[128:136], 40)
	fixtureKey(t, sourceOb.Data, 96+136, source.Address)
	binary.LittleEndian.PutUint64(sourceOb.Data[96+136+32:96+136+40], amount)
	held[sourcePos.Obligation] = sourceOb

	// Target Prime Market obligation already holds USDC.
	targetOb := fixtureAccount(targetPos.Obligation, kamino.ProgramID.String(), rent, make([]byte, kamino.ObligationSize))
	copy(targetOb.Data, kamino.ObligationDiscriminator[:])
	fixtureKey(t, targetOb.Data, 32, target.Market)
	fixtureKey(t, targetOb.Data, 64, vault)
	fixtureKey(t, targetOb.Data, 96, target.Address)
	binary.LittleEndian.PutUint64(targetOb.Data[128:136], 30_000_000_000)
	held[targetPos.Obligation] = targetOb

	ata := fixtureAccount(sourcePos.Position.VaultLiquidityATA, tokenProgram, 1, make([]byte, 165))
	fixtureKey(t, ata.Data, 0, USDCMint)
	fixtureKey(t, ata.Data, 32, vault)
	ata.Data[108] = 1
	held[sourcePos.Position.VaultLiquidityATA] = ata

	// Build a real Squads policy authorizing only the protected withdraw + deposit instructions.
	sPos := sourcePos.Position
	sPos.ObligationDepositReserves = []string{extraUSDT.Address, source.Address}
	tPos := targetPos.Position
	tPos.ObligationDepositReserves = []string{target.Address}
	extraMapPreview := map[string]KaminoPositionAccounts{
		extraUSDT.Address: {
			Reserve:     extraUSDT.Address,
			Market:      extraUSDT.Market,
			PythOracle:  extraPyth,
			ScopePrices: extraScope,
		},
	}
	previewRoute, err := buildSameMintRoute(KaminoSameMintRouteRequest{
		Vault: vault, Source: sPos, Target: tPos,
		WithdrawCollateralAmount: amount, DepositLiquidityAmount: amount, Payer: signer,
	}, extraMapPreview)
	if err != nil {
		t.Fatal(err)
	}
	var protected []RouteInstruction
	for _, ix := range previewRoute {
		if ix.Protected {
			protected = append(protected, ix)
		}
	}
	policyBytes, err := buildExactPolicyFixture(settings, signer, 0, protected)
	if err != nil {
		t.Fatal(err)
	}
	held[policy] = fixtureAccount(policy, squads.ProgramID.String(), 1, policyBytes)

	bank := 999
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		var call struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &call); err != nil {
			t.Error(err)
		}
		var floor struct {
			MinContextSlot uint64 `json:"minContextSlot"`
		}
		if len(call.Params) > 1 {
			_ = json.Unmarshal(call.Params[len(call.Params)-1], &floor)
		}
		if floor.MinContextSlot > 0 {
			t.Errorf("%s passed minContextSlot=%d on pooled RPC path", call.Method, floor.MinContextSlot)
		}
		var result any
		switch call.Method {
		case "getRecentPerformanceSamples":
			result = testPerformanceSamples
		case "getMultipleAccounts":
			var addresses []string
			_ = json.Unmarshal(call.Params[0], &addresses)
			values := make([]any, len(addresses))
			for i, addr := range addresses {
				if account, ok := held[addr]; ok {
					values[i] = map[string]any{
						"owner": account.Owner, "lamports": account.Lamports, "executable": false,
						"data": []string{base64.StdEncoding.EncodeToString(account.Data), "base64"},
					}
				}
			}
			bank++
			result = map[string]any{"context": map[string]any{"slot": bank}, "value": values}
		default:
			t.Errorf("unexpected RPC %s", call.Method)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	}))
	t.Cleanup(server.Close)

	r := &Revalidator{rpc: testChain(t, server.URL), signer: signer}
	lease := RevalidationLease{
		VaultPubkey: vault, VaultIndex: 0,
		SourceReserve: source.Address, TargetReserve: target.Address,
		LiquidityMint: USDCMint, PolicyAccount: policy,
		LiquidityAmountRaw: amount, PrincipalUSDMicros: int64(amount),
	}
	fresh, err := r.loadFreshRoute(context.Background(), lease)
	if err != nil {
		t.Fatalf("loadFreshRoute failed: %v", err)
	}
	extraReserves, err := r.loadExtraDepositReserves(context.Background(), fresh.input)
	if err != nil {
		t.Fatalf("loadExtraDepositReserves failed: %v", err)
	}
	if _, ok := extraReserves[extraUSDT.Address]; !ok {
		t.Fatalf("extra reserve %s not loaded: %+v", extraUSDT.Address, extraReserves)
	}
	route, err := buildSameMintRoute(fresh.input, extraReserves)
	if err != nil {
		t.Fatalf("buildSameMintRoute failed: %v", err)
	}
	wantSteps := []string{
		"kamino_refresh_reserve",
		"kamino_refresh_reserve",
		"kamino_refresh_reserve",
		"kamino_refresh_obligation",
		"kamino_refresh_obligation",
		"kamino_withdraw_obligation_collateral_and_redeem_reserve_collateral_v2*",
		"kamino_deposit_reserve_liquidity_and_obligation_collateral_v2*",
	}
	if len(route) != len(wantSteps) {
		t.Fatalf("got %d route instructions, want %d", len(route), len(wantSteps))
	}
	for i, want := range wantSteps {
		got := route[i].Step
		if route[i].Protected {
			got += "*"
		}
		if got != want {
			t.Fatalf("step %d = %q, want %q", i, got, want)
		}
	}
	if route[2].Accounts[0].Address != extraUSDT.Address {
		t.Fatalf("extra refresh reserve target = %s, want %s", route[2].Accounts[0].Address, extraUSDT.Address)
	}
	// Source obligation refresh must include both extraUSDT and source in slot order.
	if len(route[3].Accounts) != 4 || route[3].Accounts[2].Address != extraUSDT.Address || route[3].Accounts[3].Address != source.Address {
		t.Fatalf("source refresh_obligation accounts = %+v", route[3].Accounts)
	}

	body, policies, err := wrapSameMintRoute(route, signer, 0, policy, fresh.routePolicy, "", nil)
	if err != nil {
		t.Fatalf("wrapSameMintRoute failed: %v", err)
	}
	manifest, err := sameMintRouteALTManifest(fresh.input, extraReserves, policies.settings, policy, "", signer, body)
	if err != nil {
		t.Fatalf("sameMintRouteALTManifest failed (missing oracle provenance?): %v", err)
	}
	if err := ValidateALTManifestIntegrity(&manifest); err != nil {
		t.Fatalf("ValidateALTManifestIntegrity failed: %v", err)
	}
	// Confirm extra reserve and its distinct oracles landed in shared-market ALT scope.
	shared := map[string]bool{}
	var altAddrs []string
	for _, entry := range manifest.SharedAddresses {
		shared[entry.Address] = true
		altAddrs = append(altAddrs, entry.Address)
	}
	for _, entry := range manifest.VaultAddresses {
		altAddrs = append(altAddrs, entry.Address)
	}
	for _, wantAddr := range []string{extraUSDT.Address, extraPyth, extraScope} {
		if !shared[wantAddr] {
			t.Fatalf("expected %s in shared ALT manifest: %+v", wantAddr, manifest.SharedAddresses)
		}
	}

	// Compile into a bounded canonical v0 transaction with an ALT covering manifest addresses.
	tables := []LookupTable{{Address: testIdentity(77), Addresses: altAddrs, Active: true, UsableAfterSlot: 100, LastVerifiedSlot: 1000}}
	sim := func(wire []byte) (SimulationEvidence, error) {
		h := sha256.Sum256(wire)
		return SimulationEvidence{Slot: 1005, Succeeded: true, UnitsConsumed: 220_000, WireSHA256: hex.EncodeToString(h[:])}, nil
	}
	prep, err := prepareRoute(append(computeBudgetInstructions(400_000, 0), body...), signer, tables, testIdentity(88), 5000, 400_000, sim, "same_mint_kamino_v0")
	if err != nil {
		t.Fatalf("prepareRoute failed: %v", err)
	}
	if prep.Transaction.PacketBytes <= 0 || prep.Transaction.PacketBytes > SolanaPacketLimit {
		t.Fatalf("compiled packet bytes %d out of v0 limit %d", prep.Transaction.PacketBytes, SolanaPacketLimit)
	}
	tx, err := solana.TransactionFromBytes(prep.Transaction.UnsignedWire)
	if err != nil || tx.Message.GetVersion() != solana.MessageVersionV0 {
		t.Fatalf("compiled transaction not valid v0: err=%v", err)
	}
	msgBytes, err := tx.Message.MarshalBinary()
	if err != nil || !bytes.Equal(msgBytes, prep.Transaction.Message) {
		t.Fatalf("compiled v0 message mismatch: err=%v", err)
	}
	sig := ed25519.Sign(signerKey, msgBytes)
	tx.Signatures[0] = solana.SignatureFromBytes(sig)
	signedWire, err := tx.MarshalBinary()
	if err != nil || len(signedWire) != prep.Transaction.PacketBytes || len(signedWire) > SolanaPacketLimit {
		t.Fatalf("signed wire invalid: len=%d err=%v", len(signedWire), err)
	}
	decodedSigned, err := solana.TransactionFromBytes(signedWire)
	if err != nil || decodedSigned.VerifySignatures() != nil {
		t.Fatalf("signed v0 wire signature verification failed: err=%v", err)
	}
}

func TestBuildSameMintRouteExtraTargetSameMarketAndRefusals(t *testing.T) {
	vault := solana.PublicKey{1}
	payer := solana.PublicKey{2}
	marketA := solana.PublicKey{3}
	marketB := solana.PublicKey{4}
	resSource := solana.PublicKey{5}
	resTarget := solana.PublicKey{6}
	resExtra := solana.PublicKey{7}
	usdc := solana.MustPublicKeyFromBase58(USDCMint)
	vaultATA, err := deriveATA(vault.String(), usdc.String(), solana.TokenProgramID.String())
	if err != nil {
		t.Fatal(err)
	}
	baseReq := func(targetMarket solana.PublicKey) KaminoSameMintRouteRequest {
		return KaminoSameMintRouteRequest{
			Vault: vault.String(), Payer: payer.String(),
			Source: KaminoPositionAccounts{
				Reserve: resSource.String(), Market: marketA.String(),
				LiquidityMint: usdc.String(), CollateralMint: solana.PublicKey{11}.String(),
				LiquiditySupply: solana.PublicKey{12}.String(), CollateralSupply: solana.PublicKey{13}.String(),
				LiquidityTokenProgram: solana.TokenProgramID.String(), VaultLiquidityATA: vaultATA,
				ScopePrices:               solana.PublicKey{14}.String(),
				ObligationDepositReserves: []string{resSource.String()},
			},
			Target: KaminoPositionAccounts{
				Reserve: resTarget.String(), Market: targetMarket.String(),
				LiquidityMint: usdc.String(), CollateralMint: solana.PublicKey{21}.String(),
				LiquiditySupply: solana.PublicKey{22}.String(), CollateralSupply: solana.PublicKey{23}.String(),
				LiquidityTokenProgram: solana.TokenProgramID.String(), VaultLiquidityATA: vaultATA,
				ScopePrices:               solana.PublicKey{24}.String(),
				ObligationDepositReserves: []string{resTarget.String()},
			},
			WithdrawCollateralAmount: 100, DepositLiquidityAmount: 100,
		}
	}

	t.Run("target obligation holding extra deposit reserve keeps full footprint", func(t *testing.T) {
		req := baseReq(marketB)
		req.Target.ObligationDepositReserves = []string{resExtra.String(), resTarget.String()}
		extra := map[string]KaminoPositionAccounts{
			resExtra.String(): {Reserve: resExtra.String(), Market: marketB.String(), ScopePrices: solana.PublicKey{24}.String()},
		}
		route, err := buildSameMintRoute(req, extra)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// 0: refresh(src), 1: refresh(tgt), 2: refresh(extra), 3: refreshOb(src), 4: refreshOb(tgt, [extra,tgt]), 5: withdraw, 6: deposit
		if len(route) != 7 {
			t.Fatalf("got %d instructions, want 7", len(route))
		}
		if route[2].Accounts[0].Address != resExtra.String() {
			t.Fatalf("expected extra reserve refresh at 2, got %+v", route[2])
		}
		if len(route[4].Accounts) != 4 || route[4].Accounts[2].Address != resExtra.String() || route[4].Accounts[3].Address != resTarget.String() {
			t.Fatalf("target refresh_obligation lost extra reserve: %+v", route[4].Accounts)
		}
	})

	t.Run("same-market shared obligation drops fully withdrawn source before deposit refresh", func(t *testing.T) {
		req := baseReq(marketA)
		req.Source.ObligationDepositReserves = []string{resExtra.String(), resSource.String()}
		req.Target.ObligationDepositReserves = []string{resExtra.String(), resSource.String()}
		extra := map[string]KaminoPositionAccounts{
			resExtra.String(): {Reserve: resExtra.String(), Market: marketA.String(), ScopePrices: solana.PublicKey{14}.String()},
		}
		route, err := buildSameMintRoute(req, extra)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// 0: refresh(src), 1: refresh(tgt), 2: refresh(extra), 3: refreshOb(shared,[extra,src]), 4: withdraw, 5: refreshOb(shared,[extra]), 6: deposit
		if len(route) != 7 {
			t.Fatalf("got %d instructions, want 7", len(route))
		}
		if route[5].Step != "kamino_refresh_obligation" || len(route[5].Accounts) != 3 || route[5].Accounts[2].Address != resExtra.String() {
			t.Fatalf("post-withdraw shared refresh_obligation = %+v, want only extra reserve", route[5].Accounts)
		}
	})

	t.Run("borrowed obligation refused even when extra reserve map supplied", func(t *testing.T) {
		req := baseReq(marketB)
		req.Source.ObligationBorrowReserves = []string{resExtra.String()}
		extra := map[string]KaminoPositionAccounts{
			resExtra.String(): {Reserve: resExtra.String(), Market: marketA.String(), ScopePrices: solana.PublicKey{14}.String()},
		}
		if _, err := buildSameMintRoute(req, extra); err == nil || !strings.Contains(err.Error(), "outside the route") {
			t.Fatalf("expected borrow refusal, got %v", err)
		}
	})

	t.Run("BuildSameMintRoute without extra reserve identities still refuses unknown footprint", func(t *testing.T) {
		req := baseReq(marketB)
		req.Source.ObligationDepositReserves = []string{resExtra.String(), resSource.String()}
		if _, err := BuildSameMintRoute(req); err == nil || !strings.Contains(err.Error(), "outside the route") {
			t.Fatalf("expected outside-the-route refusal, got %v", err)
		}
	})

	t.Run("extra reserve from wrong market refused", func(t *testing.T) {
		req := baseReq(marketB)
		req.Source.ObligationDepositReserves = []string{resExtra.String(), resSource.String()}
		extra := map[string]KaminoPositionAccounts{
			resExtra.String(): {Reserve: resExtra.String(), Market: marketB.String(), ScopePrices: solana.PublicKey{24}.String()},
		}
		if _, err := buildSameMintRoute(req, extra); err == nil || !strings.Contains(err.Error(), "market mismatch") {
			t.Fatalf("expected market mismatch refusal, got %v", err)
		}
	})
}
