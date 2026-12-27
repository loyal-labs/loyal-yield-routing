package webapp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/autodeposit"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earncatalog"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const rotationTestCap = 250_000_000

// rotationSVM runs the Squads program deployed on mainnet and the real
// Subscriptions program behind the RPC client production uses.
type rotationSVM struct {
	t      *testing.T
	client *chain.Client
	owner  solana.PrivateKey
	router ed25519.PrivateKey
	routes earnRoutes
	earn   EarnAccount
	url    string
}

func newRotationSVM(t *testing.T) *rotationSVM {
	t.Helper()
	harness := os.Getenv("SVM_HARNESS")
	if harness == "" {
		t.Skip("SVM_HARNESS is unset; build the fleet-local-svm example to run this")
	}
	owner := solana.PrivateKey(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{31}, 32)))
	router := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{32}, 32))
	settingsSeed := [16]byte{77}
	settings, bump, err := squads.SettingsAddress(settingsSeed)
	if err != nil {
		t.Fatal(err)
	}
	vault, _, err := squads.SmartAccountAddress(settings, earnprep.EarnVaultIndex)
	if err != nil {
		t.Fatal(err)
	}
	settingsData := encodeTestSquadsSettings(t, owner.PublicKey(), nil)
	copy(settingsData[8:], settingsSeed[:])
	copy(settingsData[24:], make([]byte, 32)) // autonomous: no settings authority
	settingsData[87] = bump
	settingsData = append(settingsData, make([]byte, 64)...)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	command := exec.CommandContext(ctx, harness)
	command.Env = append(os.Environ(), "SQUADS_SMART_ACCOUNT_PROGRAM_SO=../../../../crates/squads-test-harness/fixtures/squads/squads_smart_account_mainnet.so")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewReader(output)
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		_, _ = input.Write(append(body, '\n'))
		reply, _ := replies.ReadBytes('\n')
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	}))
	t.Cleanup(func() {
		server.Close()
		_ = input.Close()
		if err := command.Wait(); err != nil {
			t.Errorf("local SVM failed: %v\n%s", err, stderr.String())
		}
		cancel()
	})

	account := func(owner solana.PublicKey, lamports uint64, data []byte) map[string]any {
		return map[string]any{"Owner": owner.String(), "Lamports": lamports, "Data": data, "Executable": false}
	}
	usdc := solana.MustPublicKeyFromBase58(earncatalog.USDC)
	token := func(holder solana.PublicKey, amount uint64) (string, map[string]any) {
		ata, err := spl.AssociatedTokenAddress(holder, usdc, solana.TokenProgramID)
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 165)
		copy(data, usdc[:])
		copy(data[32:], holder[:])
		binary.LittleEndian.PutUint64(data[64:], amount)
		data[108] = 1
		return ata.String(), account(solana.TokenProgramID, 10_000_000, data)
	}
	// Mainnet's rent today: 2,575 lamports a byte, with no threshold multiplier.
	rent := binary.LittleEndian.AppendUint64(nil, 2_575)
	rent = binary.LittleEndian.AppendUint64(rent, math.Float64bits(1))
	rent = append(rent, 0)
	mint := make([]byte, 82)
	binary.LittleEndian.PutUint64(mint[36:], 1_000_000_000)
	mint[44], mint[45] = 6, 1
	accounts := map[string]map[string]any{
		owner.PublicKey().String():                                     account(solana.SystemProgramID, 1_000_000_000, nil),
		solana.PublicKey(router.Public().(ed25519.PublicKey)).String(): account(solana.SystemProgramID, 1_000_000_000, nil),
		settings.String():                                              account(squads.ProgramID, 100_000_000, settingsData),
		vault.String():                                                 account(solana.SystemProgramID, 1_000_000_000, nil),
		solana.SysVarRentPubkey.String():                               account(solana.MustPublicKeyFromBase58("Sysvar1111111111111111111111111111111111111"), 1_000_000, rent),
		usdc.String():                                                  account(solana.TokenProgramID, 10_000_000, mint),
	}
	for holder, amount := range map[solana.PublicKey]uint64{owner.PublicKey(): 1_000_000_000, vault: 0} {
		address, value := token(holder, amount)
		accounts[address] = value
	}
	for address, value := range accounts {
		value["Address"] = address
	}
	client, err := chain.New(server.URL, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	s := &rotationSVM{
		t: t, client: client, owner: owner, router: router, url: server.URL,
		earn: EarnAccount{
			Principal: Principal{Wallet: owner.PublicKey(), Settings: settings, SmartAccount: vault},
			Vault:     vault,
			Cluster:   LoyalMainnetBeta,
		},
	}
	s.routes = earnRoutes{Earn: Earn{Chain: client, Cluster: Mainnet, PolicySigner: solana.PublicKey(router.Public().(ed25519.PublicKey))}}
	s.rpc("initialize", map[string]any{"accounts": accounts}, nil)
	return s
}

func (s *rotationSVM) rpc(method string, params, out any) {
	s.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		s.t.Fatal(err)
	}
	response, err := http.Post(s.url, "application/json", bytes.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	defer response.Body.Close()
	var envelope struct{ Result, Error json.RawMessage }
	if err := json.NewDecoder(response.Body).Decode(&envelope); err != nil || len(envelope.Error) > 0 {
		s.t.Fatalf("%s: %v %s", method, err, envelope.Error)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			s.t.Fatal(err)
		}
	}
}

// land sends a signed wire and reports the on-chain error, "null" for none.
func (s *rotationSVM) land(wireBase64 string) string {
	s.t.Helper()
	var signature string
	s.rpc("sendTransaction", []any{wireBase64}, &signature)
	var statuses struct {
		Value []struct{ Err json.RawMessage }
	}
	s.rpc("getSignatureStatuses", []any{[]string{signature}}, &statuses)
	return string(statuses.Value[0].Err)
}

func (s *rotationSVM) blockhash() solana.Hash {
	s.t.Helper()
	s.rpc("expireBlockhash", []any{}, nil)
	hash, _, _, err := s.client.Blockhash(s.t.Context(), rpc.CommitmentConfirmed, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return hash
}

func (s *rotationSVM) ownerSends(instructions ...squads.Instruction) {
	s.t.Helper()
	tx, err := earnprep.CompileV0(s.owner.PublicKey(), s.blockhash(), instructions, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := tx.Sign(func(solana.PublicKey) *solana.PrivateKey { return &s.owner }); err != nil {
		s.t.Fatal(err)
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		s.t.Fatal(err)
	}
	if len(wire) > depositMaxPacketBytes {
		s.t.Fatalf("transaction takes %d bytes", len(wire))
	}
	if failure := s.land(base64.StdEncoding.EncodeToString(wire)); failure != "null" {
		s.t.Fatalf("owner transaction failed: %s", failure)
	}
}

func (s *rotationSVM) installs(seed uint64, delegate solana.PublicKey, constraints []squads.InstructionConstraintView) solana.PublicKey {
	s.t.Helper()
	ix, err := squads.PolicyApply{
		Settings: s.earn.Settings, RentPayer: s.earn.Wallet, Signer: s.earn.Wallet,
		Delegate: delegate, Seed: seed, VaultIndex: earnprep.EarnVaultIndex, Constraints: constraints,
	}.Instruction()
	if err != nil {
		s.t.Fatal(err)
	}
	s.ownerSends(ix)
	policy, _, err := squads.PolicyAddress(s.earn.Settings, seed)
	if err != nil {
		s.t.Fatal(err)
	}
	return policy
}

func (s *rotationSVM) account(key solana.PublicKey) *chain.Account {
	s.t.Helper()
	_, accounts, err := s.client.Accounts(s.t.Context(), []solana.PublicKey{key}, rpc.CommitmentConfirmed, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return accounts[0]
}

func (s *rotationSVM) lamports(key solana.PublicKey) uint64 {
	s.t.Helper()
	if account := s.account(key); account != nil {
		return account.Lamports
	}
	return 0
}

// prepare is what the rotate endpoint does, with the database answer supplied.
func (s *rotationSVM) prepare(current solana.PublicKey) *EarnPolicyRotatePrepareResponse {
	s.t.Helper()
	state, err := s.routes.resolveEarnPolicyRotationState(s.t.Context(), s.earn)
	if err != nil {
		s.t.Fatal(err)
	}
	if !state.required() {
		return nil
	}
	update, err := carryAutodeposit(s.earn, s.routes.PolicySigner, state, []string{current.String()})
	if err != nil {
		s.t.Fatal(err)
	}
	response, err := buildEarnPolicyRotationResponse(s.earn, state, update, s.routes.PolicySigner)
	if err != nil {
		s.t.Fatal(err)
	}
	return response
}

// setsUpAutodeposit signs the delegation half of an Autodeposit setup.
func (s *rotationSVM) setsUpAutodeposit() (authority, delegation solana.PublicKey) {
	s.t.Helper()
	usdc := solana.MustPublicKeyFromBase58(earncatalog.USDC)
	walletATA, err := spl.AssociatedTokenAddress(s.earn.Wallet, usdc, solana.TokenProgramID)
	if err != nil {
		s.t.Fatal(err)
	}
	authority = autodepositSubscriptionAuthority(s.earn.Wallet, usdc)
	delegation = autodepositRecurringDelegation(authority, s.earn.Wallet, s.earn.Vault, 1)
	s.ownerSends(squads.Instruction{ProgramID: autodepositSubscriptionsProgram, Data: []byte{0}, Accounts: []solana.AccountMeta{
		{PublicKey: s.earn.Wallet, IsSigner: true, IsWritable: true},
		{PublicKey: authority, IsWritable: true},
		{PublicKey: usdc},
		{PublicKey: walletATA, IsWritable: true},
		{PublicKey: solana.SystemProgramID},
		{PublicKey: solana.TokenProgramID},
	}})
	data := []byte{2}
	for _, value := range []uint64{1, rotationTestCap, autodepositMonthPeriodSeconds, 0, 0} {
		data = binary.LittleEndian.AppendUint64(data, value)
	}
	data = append(data, s.account(authority).Data[98:106]...)
	s.ownerSends(squads.Instruction{ProgramID: autodepositSubscriptionsProgram, Data: data, Accounts: []solana.AccountMeta{
		{PublicKey: s.earn.Wallet, IsSigner: true, IsWritable: true},
		{PublicKey: authority},
		{PublicKey: delegation, IsWritable: true},
		{PublicKey: s.earn.Vault},
		{PublicKey: solana.SystemProgramID},
	}})
	return authority, delegation
}

// pull is the wire the retail engine signs with router for amount.
func (s *rotationSVM) pull(router ed25519.PrivateKey, policy, delegation solana.PublicKey, amount int64) (string, error) {
	s.t.Helper()
	builder, err := autodeposit.NewSweepWireBuilder(router, autodeposit.NewRPCChain(s.client).ReadAccounts)
	if err != nil {
		s.t.Fatal(err)
	}
	usdc := solana.MustPublicKeyFromBase58(earncatalog.USDC)
	ata := func(holder solana.PublicKey) string {
		address, err := spl.AssociatedTokenAddress(holder, usdc, solana.TokenProgramID)
		if err != nil {
			s.t.Fatal(err)
		}
		return address.String()
	}
	wire, err := builder.BuildPull(s.t.Context(), autodeposit.PullWireRequest{
		// A pull never reads the reserve, market or route policy; they only have
		// to be keys.
		Plan: autodeposit.DepositPlan{Version: 1, AmountRaw: amount, LiquidityMint: usdc.String(), Reserve: usdc.String(), Market: usdc.String(), Target: autodeposit.DepositPlanTarget{
			RoutePolicyAccount: usdc.String(),
			Settings:           s.earn.Settings.String(), VaultIndex: int(earnprep.EarnVaultIndex), Wallet: s.earn.Wallet.String(),
			WalletUsdcAta: ata(s.earn.Wallet), WalletTokenAta: ata(s.earn.Wallet), VaultPubkey: s.earn.Vault.String(),
			VaultUsdcAta: ata(s.earn.Vault), VaultTokenAta: ata(s.earn.Vault), TokenMint: usdc.String(), SweepPolicyAccount: policy.String(),
		}},
		RecurringDelegation: delegation.String(), RecentBlockhash: s.blockhash().String(), LastValidBlockHeight: 5_000,
	})
	if err != nil {
		return "", err
	}
	return wire.SignedTransactionBase64, nil
}

func (s *rotationSVM) sweeps(router ed25519.PrivateKey, policy, delegation solana.PublicKey, amount int64) string {
	s.t.Helper()
	wire, err := s.pull(router, policy, delegation, amount)
	if err != nil {
		return err.Error()
	}
	return s.land(wire)
}

// landsAs sends a built pull signed by router, past the engine's own checks, so
// that only the programs on chain can refuse it.
func (s *rotationSVM) landsAs(router ed25519.PrivateKey, wireBase64 string) string {
	s.t.Helper()
	tx, err := solana.TransactionFromBase64(wireBase64)
	if err != nil {
		s.t.Fatal(err)
	}
	tx.Message.AccountKeys[0] = solana.PublicKey(router.Public().(ed25519.PublicKey))
	tx.Message.RecentBlockhash = s.blockhash()
	key := solana.PrivateKey(router)
	if _, err := tx.Sign(func(solana.PublicKey) *solana.PrivateKey { return &key }); err != nil {
		s.t.Fatal(err)
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		s.t.Fatal(err)
	}
	return s.land(base64.StdEncoding.EncodeToString(wire))
}

func TestSVMRotationKeepsAutodepositWhenInterruptedAfterEveryTransaction(t *testing.T) {
	s := newRotationSVM(t)
	routeRules, err := EarnRoutePayload(s.earn.Cluster, s.earn.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupRules, err := EarnSetupPayload(s.earn.Cluster, s.earn.Vault)
	if err != nil {
		t.Fatal(err)
	}
	_, delegation := s.setsUpAutodeposit()
	autodepositRules := testAutodepositConstraint(t, s.earn, rotationTestCap)
	s.installs(1, retiredCompromisedRouterSigner, routeRules)
	s.installs(2, retiredCompromisedRouterSigner, setupRules)
	policy := s.installs(3, retiredCompromisedRouterSigner, autodepositRules)
	delegated := s.account(delegation)
	if failure := s.sweeps(s.router, policy, delegation, 1_000_000); !strings.Contains(failure, "does not exclusively delegate") {
		t.Fatalf("sweep through a policy that names the retired router: %s", failure)
	}

	// The wallet holds no more than the requirement asks for.
	response := s.prepare(policy)
	required, err := s.routes.rotationRequirement(t.Context(), response.Transactions)
	if err != nil {
		t.Fatal(err)
	}
	s.ownerSends(squads.Instruction{
		ProgramID: solana.SystemProgramID,
		Data:      binary.LittleEndian.AppendUint64([]byte{2, 0, 0, 0}, s.lamports(s.earn.Wallet)-required-dprepLamportsPerSignature),
		Accounts:  []solana.AccountMeta{{PublicKey: s.earn.Wallet, IsSigner: true, IsWritable: true}, {PublicKey: s.earn.Vault, IsWritable: true}},
	})

	var stages []string
	for ; response != nil; response = s.prepare(policy) {
		if len(stages) > 3 {
			t.Fatalf("rotation does not finish: %v", stages)
		}
		first := response.Transactions[0]
		if last := response.Transactions[len(response.Transactions)-1]; last.Stage != "update_autodeposit" || *last.UpdatedPolicyAccount != policy.String() {
			t.Fatalf("a rotation resumed after %v forgot Autodeposit: %+v", stages, last)
		}
		ix := decodeWireOperationInstruction(t, first.Operation)
		before := s.lamports(s.earn.Wallet)
		s.ownerSends(ix)
		written := first.UpdatedPolicyAccount
		if written == nil {
			written = first.CreatedPolicyAccount
		}
		policy := s.account(solana.MustPublicKeyFromBase58(*written))
		if uint64(len(policy.Data)) != first.cost.accountSpace {
			t.Fatalf("%s wrote a %d-byte policy, priced %d", first.Stage, len(policy.Data), first.cost.accountSpace)
		}
		rent := map[uint64]uint64{first.cost.accountSpace: policy.Lamports}
		want := before - dprepLamportsPerSignature - first.cost.rentDue(rent) + first.cost.refundLamports
		if got := s.lamports(s.earn.Wallet); got != want {
			t.Fatalf("%s left the wallet %d lamports, want %d", first.Stage, got, want)
		}
		stages = append(stages, first.Stage)
	}
	if want := []string{"atomic_rotate", "setup_finalize", "update_autodeposit"}; !slices.Equal(stages, want) {
		t.Fatalf("stages = %v, want %v", stages, want)
	}

	updated := s.account(policy)
	decoded, err := squads.DecodeProgramInteractionPolicy(updated)
	if err != nil {
		t.Fatal(err)
	}
	if !squads.ConstraintsEqual(decoded.Constraints, autodepositRules) || decoded.Seed != 3 || !slices.Equal(decoded.Signers, []solana.PublicKey{s.routes.PolicySigner}) {
		t.Fatalf("updated Autodeposit policy = %+v", decoded)
	}
	if !bytes.Equal(s.account(delegation).Data, delegated.Data) {
		t.Fatal("rotation changed the recurring delegation")
	}
	if failure := s.sweeps(s.router, policy, delegation, 1_000_000); failure != "null" {
		t.Fatalf("the current router cannot sweep after the rotation: %s", failure)
	}
}

// The update moves the right to pull from the old router to the new one and
// leaves the month's limit where it was, including what was already used.
func TestSVMUpdatedAutodepositMovesOnlyTheRightToPull(t *testing.T) {
	s := newRotationSVM(t)
	old := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{33}, 32))
	oldRouter := solana.PublicKey(old.Public().(ed25519.PublicKey))
	s.ownerSends(squads.Instruction{
		ProgramID: solana.SystemProgramID,
		Data:      binary.LittleEndian.AppendUint64([]byte{2, 0, 0, 0}, 100_000_000),
		Accounts:  []solana.AccountMeta{{PublicKey: s.earn.Wallet, IsSigner: true, IsWritable: true}, {PublicKey: oldRouter, IsWritable: true}},
	})
	_, delegation := s.setsUpAutodeposit()
	policy := s.installs(1, oldRouter, testAutodepositConstraint(t, s.earn, rotationTestCap))
	expect := func(step, failure, want string, vaultHolds uint64) {
		t.Helper()
		if want == "null" && failure != want || !strings.Contains(failure, want) {
			t.Fatalf("%s: %s, want %s", step, failure, want)
		}
		ata, err := spl.AssociatedTokenAddress(s.earn.Vault, solana.MustPublicKeyFromBase58(earncatalog.USDC), solana.TokenProgramID)
		if err != nil {
			t.Fatal(err)
		}
		if held := binary.LittleEndian.Uint64(s.account(ata).Data[64:]); held != vaultHolds {
			t.Fatalf("%s: the vault holds %d, want %d", step, held, vaultHolds)
		}
	}
	const notASigner, overTheLimit, noDelegation = `"Custom":6006`, `"Custom":400`, `"Custom":6032`

	built, err := s.pull(old, policy, delegation, 1)
	if err != nil {
		t.Fatal(err)
	}
	expect("new router before the update", s.landsAs(s.router, built), notASigner, 0)
	expect("old router before the update", s.sweeps(old, policy, delegation, 100_000_000), "null", 100_000_000)

	update, err := buildAutodepositUpdate(s.earn, s.routes.PolicySigner, s.account(policy))
	if err != nil {
		t.Fatal(err)
	}
	s.ownerSends(update.instruction)

	if built, err = s.pull(s.router, policy, delegation, 1_000_000); err != nil {
		t.Fatal(err)
	}
	expect("old router after the update", s.landsAs(old, built), notASigner, 100_000_000)
	expect("new router over the rest of the limit", s.sweeps(s.router, policy, delegation, rotationTestCap-100_000_000+1), overTheLimit, 100_000_000)
	expect("new router within the limit", s.sweeps(s.router, policy, delegation, 149_000_000), "null", 249_000_000)

	s.ownerSends(squads.Instruction{ProgramID: autodepositSubscriptionsProgram, Data: []byte{earncatalog.DelegationDiscriminator}, Accounts: []solana.AccountMeta{
		{PublicKey: s.earn.Wallet, IsSigner: true, IsWritable: true},
		{PublicKey: delegation, IsWritable: true},
	}})
	expect("new router after the owner revoked", s.landsAs(s.router, built), noDelegation, 249_000_000)
}

// USDC pulled into the vault comes back on the owner's signature alone: first a
// withdrawal without any Earn policy on record, then the end of the update.
func TestSVMOwnerTakesPulledUSDCBackWithoutAPolicy(t *testing.T) {
	s := newRotationSVM(t)
	held := func(holder solana.PublicKey) uint64 {
		t.Helper()
		ata, _ := testUSDCAccount(t, holder, 0)
		return binary.LittleEndian.Uint64(s.account(ata).Data[64:])
	}
	signs := func(op DepositWirePreparedOperation) {
		t.Helper()
		var instructions []squads.Instruction
		for _, wire := range op.Instructions {
			instructions = append(instructions, decodeWireInstruction(t, wire))
		}
		s.ownerSends(instructions...)
	}
	_, delegation := s.setsUpAutodeposit()
	rules := testAutodepositConstraint(t, s.earn, rotationTestCap)
	puller := s.installs(1, s.routes.PolicySigner, rules)
	s.installs(2, retiredCompromisedRouterSigner, rules)
	before := held(s.earn.Wallet)
	if failure := s.sweeps(s.router, puller, delegation, rotationTestCap); failure != "null" {
		t.Fatalf("pull: %s", failure)
	}

	vaultATA, _ := testUSDCAccount(t, s.earn.Vault, 0)
	response, err := wprepPrepare(t.Context(), noPolicies{}, wprepDeps{Chain: s.client}, s.earn, s.routes.PolicySigner,
		[]byte(`{"amountRaw":"100000000","sourceId":"idle:`+vaultATA.String()+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	signs(response.PreparedWithdraw.Prepared)
	if wallet, vault := held(s.earn.Wallet), held(s.earn.Vault); wallet != before-rotationTestCap+100_000_000 || vault != rotationTestCap-100_000_000 {
		t.Fatalf("after the withdrawal the wallet holds %d and the vault %d", wallet, vault)
	}

	rotation := s.prepare(solana.PublicKey{})
	if stages := rotationStages(rotation); !slices.Equal(stages, []string{"remove_retired"}) {
		t.Fatalf("stages = %v", stages)
	}
	idle, err := s.routes.idleVault(t.Context(), s.earn)
	if err != nil {
		t.Fatal(err)
	}
	last, err := s.routes.buildIdleReturn(t.Context(), s.earn, uint64(idle.usdc(s.earn).AmountRaw))
	if err != nil {
		t.Fatal(err)
	}
	signs(rotation.Transactions[0].Operation)
	lamports := s.lamports(s.earn.Wallet)
	signs(last.Operation)
	if wallet, vault := held(s.earn.Wallet), held(s.earn.Vault); wallet != before || vault != 0 {
		t.Fatalf("after the update the wallet holds %d, want %d, and the vault %d", wallet, before, vault)
	}
	ata, _ := testUSDCAccount(t, s.earn.Wallet, 0)
	rent := map[uint64]uint64{last.cost.accountSpace: s.lamports(ata)}
	if got := s.lamports(s.earn.Wallet); got != lamports-dprepLamportsPerSignature-last.cost.rentDue(rent) {
		t.Fatalf("the return cost %d lamports", lamports-got)
	}
}
