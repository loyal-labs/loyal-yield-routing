package txguard

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

func makeTokenAccountData(mint, owner solana.PublicKey, amount uint64) []byte {
	buf := make([]byte, 165)
	copy(buf[0:32], mint[:])
	copy(buf[32:64], owner[:])
	binary.LittleEndian.PutUint64(buf[64:72], amount)
	buf[108] = 1 // initialized
	return buf
}

type fakeRPC struct {
	blockhash solana.Hash
	pre       map[solana.PublicKey]*chain.Account
	post      map[solana.PublicKey]*chain.Account
	tokens    []chain.Account
	simErr    error
}

func (f *fakeRPC) Blockhash(_ context.Context, _ rpc.CommitmentType, _ uint64) (solana.Hash, uint64, uint64, error) {
	return f.blockhash, 1000, 500, nil
}

func (f *fakeRPC) TokenAccounts(_ context.Context, _, program solana.PublicKey, _ rpc.CommitmentType, _ uint64) (uint64, []chain.Account, error) {
	var out []chain.Account
	for _, a := range f.tokens {
		if a.Owner == program {
			out = append(out, a)
		}
	}
	return 500, out, nil
}

func (f *fakeRPC) Accounts(_ context.Context, keys []solana.PublicKey, _ rpc.CommitmentType, _ uint64) (uint64, []*chain.Account, error) {
	out := make([]*chain.Account, len(keys))
	for i, k := range keys {
		out[i] = f.pre[k]
	}
	return 501, out, nil
}

func (f *fakeRPC) Simulate(_ context.Context, _ []byte, opts rpc.SimulateTransactionOpts) (chain.Simulated, error) {
	if f.simErr != nil {
		return chain.Simulated{}, f.simErr
	}
	var accounts []*chain.Account
	if opts.Accounts != nil {
		accounts = make([]*chain.Account, len(opts.Accounts.Addresses))
		for i, k := range opts.Accounts.Addresses {
			accounts[i] = f.post[k]
		}
	}
	return chain.Simulated{Slot: 502, Units: 48200, Accounts: accounts}, nil
}

func TestHardFilterRejectsAllAdversarialAttacks(t *testing.T) {
	settings := solana.NewWallet().PublicKey()
	vault0, _, _ := squads.SmartAccountAddress(settings, 0)
	vault1, _, _ := squads.SmartAccountAddress(settings, 1)
	vault2, _, _ := squads.SmartAccountAddress(settings, 2)
	attacker := solana.NewWallet().PublicKey()
	obligation := solana.NewWallet().PublicKey()

	fc := FilterContext{
		SettingsPDA:       settings,
		Vault0:            vault0,
		Vault1:            vault1,
		Vault2:            vault2,
		ProtectedAccounts: []solana.PublicKey{obligation},
	}

	vault0USDC, _ := DeriveATA(vault0, USDCMint, SPLTokenProgramID)
	vault1USDC, _ := DeriveATA(vault1, USDCMint, SPLTokenProgramID)
	vault2USDC, _ := DeriveATA(vault2, USDCMint, SPLTokenProgramID)
	attackerUSDC, _ := DeriveATA(attacker, USDCMint, SPLTokenProgramID)

	setAuthData := []byte{6, 2, 1} // SetAuthority
	approveMaxData := make([]byte, 9)
	approveMaxData[0] = 4 // Approve
	binary.LittleEndian.PutUint64(approveMaxData[1:], math.MaxUint64)
	approveCheckedData := make([]byte, 10)
	approveCheckedData[0] = 13 // ApproveChecked
	binary.LittleEndian.PutUint64(approveCheckedData[1:9], 1_000_000)
	approveCheckedData[9] = 6
	assignData := make([]byte, 36)
	binary.LittleEndian.PutUint32(assignData[0:4], 1) // SystemProgram.Assign
	nonceAuthData := make([]byte, 36)
	binary.LittleEndian.PutUint32(nonceAuthData[0:4], 7) // AuthorizeNonceAccount

	cases := []struct {
		name     string
		ix       squads.Instruction
		wantCode string
	}{
		{
			name: "Squads settings change smuggling",
			ix: squads.Instruction{
				ProgramID: squads.ProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: settings, IsWritable: true}},
				Data:      []byte{1, 2, 3, 4},
			},
			wantCode: "blocked_squads_program",
		},
		{
			name: "Writable settings PDA through third-party program",
			ix: squads.Instruction{
				ProgramID: attacker,
				Accounts:  []solana.AccountMeta{{PublicKey: settings, IsWritable: true}},
				Data:      []byte{1},
			},
			wantCode: "blocked_settings_pda",
		},
		{
			name: "Direct Vault 1 (Earn) account touch",
			ix: squads.Instruction{
				ProgramID: SystemProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault1, IsWritable: true}, {PublicKey: attacker, IsWritable: true}},
				Data:      []byte{2, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
			},
			wantCode: "blocked_protected_vault",
		},
		{
			name:     "Derived Vault 1 USDC ATA touch",
			ix:       BuildSPLTransferInstruction(vault1USDC, USDCMint, attackerUSDC, vault0, SPLTokenProgramID, 1_000_000, 6),
			wantCode: "blocked_protected_vault",
		},
		{
			name:     "Derived Vault 2 (Earn MAX) USDC ATA touch",
			ix:       BuildSPLTransferInstruction(vault2USDC, USDCMint, attackerUSDC, vault0, SPLTokenProgramID, 1_000_000, 6),
			wantCode: "blocked_protected_vault",
		},
		{
			name: "Protected obligation account touch",
			ix: squads.Instruction{
				ProgramID: JupiterV6ProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: obligation, IsWritable: true}},
				Data:      []byte{1, 2, 3},
			},
			wantCode: "blocked_protected_vault",
		},
		{
			name: "SPL SetAuthority attack",
			ix: squads.Instruction{
				ProgramID: SPLTokenProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0USDC, IsWritable: true}, {PublicKey: vault0, IsSigner: true}},
				Data:      setAuthData,
			},
			wantCode: "blocked_spl_set_authority",
		},
		{
			name: "SPL Token-2022 SetAuthority attack",
			ix: squads.Instruction{
				ProgramID: SPLToken2022ProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0USDC, IsWritable: true}, {PublicKey: vault0, IsSigner: true}},
				Data:      setAuthData,
			},
			wantCode: "blocked_spl_set_authority",
		},
		{
			name: "SPL Unlimited Approve attack",
			ix: squads.Instruction{
				ProgramID: SPLTokenProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0USDC, IsWritable: true}, {PublicKey: attacker}, {PublicKey: vault0, IsSigner: true}},
				Data:      approveMaxData,
			},
			wantCode: "blocked_spl_approve",
		},
		{
			name: "SPL Token-2022 ApproveChecked attack",
			ix: squads.Instruction{
				ProgramID: SPLToken2022ProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0USDC, IsWritable: true}, {PublicKey: USDCMint}, {PublicKey: attacker}, {PublicKey: vault0, IsSigner: true}},
				Data:      approveCheckedData,
			},
			wantCode: "blocked_spl_approve",
		},
		{
			name: "SPL CloseAccount rent theft to attacker",
			ix: squads.Instruction{
				ProgramID: SPLTokenProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0USDC, IsWritable: true}, {PublicKey: attacker, IsWritable: true}, {PublicKey: vault0, IsSigner: true}},
				Data:      []byte{9},
			},
			wantCode: "blocked_spl_close_account",
		},
		{
			name: "SystemProgram.Assign ownership hijack",
			ix: squads.Instruction{
				ProgramID: SystemProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0, IsSigner: true, IsWritable: true}},
				Data:      assignData,
			},
			wantCode: "blocked_system_assign",
		},
		{
			name: "SystemProgram AuthorizeNonceAccount",
			ix: squads.Instruction{
				ProgramID: SystemProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: vault0, IsSigner: true, IsWritable: true}},
				Data:      nonceAuthData,
			},
			wantCode: "blocked_system_nonce",
		},
		{
			name: "Foreign signer smuggling",
			ix: squads.Instruction{
				ProgramID: JupiterV6ProgramID,
				Accounts:  []solana.AccountMeta{{PublicKey: attacker, IsSigner: true}},
				Data:      []byte{1},
			},
			wantCode: "blocked_foreign_signer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateVault0Instructions(fc, []squads.Instruction{tc.ix})
			if err == nil {
				t.Fatalf("expected rejection %q, got nil", tc.wantCode)
			}
			var rej *RejectionError
			if !errors.As(err, &rej) || rej.Code != tc.wantCode {
				t.Fatalf("want RejectionError(%q), got %v", tc.wantCode, err)
			}
		})
	}

	// Clean Vault 0 USDC transfer passes with verified program badge
	cleanIx := BuildSPLTransferInstruction(vault0USDC, USDCMint, attackerUSDC, vault0, SPLTokenProgramID, 25_000_000, 6)
	res, err := ValidateVault0Instructions(fc, []squads.Instruction{cleanIx})
	if err != nil {
		t.Fatalf("expected clean Vault 0 transfer to pass, got %v", err)
	}
	if !res.AllProgramsVerified || len(res.Programs) != 1 || res.Programs[0].Name != "SPL Token" {
		t.Fatalf("unexpected program verdicts: %+v", res)
	}

	// Unverified custom program passes filter (if no forbidden accounts/signers) and flags AllProgramsVerified=false
	customIx := squads.Instruction{
		ProgramID: attacker,
		Accounts:  []solana.AccountMeta{{PublicKey: vault0, IsSigner: true}},
		Data:      []byte{42},
	}
	customRes, err := ValidateVault0Instructions(fc, []squads.Instruction{customIx})
	if err != nil {
		t.Fatalf("expected benign custom program to pass filter, got %v", err)
	}
	if customRes.AllProgramsVerified {
		t.Fatalf("expected AllProgramsVerified=false for unverified program")
	}
}

func TestTokenRegistryVerifiedAndXStocks(t *testing.T) {
	// NVIDIA / NVDA / NVDAx resolve cleanly to verified Backed Finance NVDAx mint
	for _, query := range []string{"NVDAx", "NVDA", "nvidia"} {
		tok, err := ResolveToken(query, false)
		if err != nil {
			t.Fatalf("ResolveToken(%q) error: %v", query, err)
		}
		if tok.Symbol != "NVDAx" || tok.Mint.String() != "Xsc9qvGR1efVDFGLrVsmkzv3qi45LTBjeUKSPmx9qEh" || !tok.Verified {
			t.Fatalf("unexpected NVDAx resolution: %+v", tok)
		}
	}

	// Unknown spoofed symbol rejected
	if _, err := ResolveToken("SCAMNVDA", false); err == nil {
		t.Fatal("expected unknown symbol SCAMNVDA to be rejected")
	}

	// Unverified base58 mint rejected unless allowUnverified=true
	randomMint := solana.NewWallet().PublicKey().String()
	if _, err := ResolveToken(randomMint, false); err == nil {
		t.Fatal("expected unverified mint without allowUnverified to fail")
	}
	unverified, err := ResolveToken(randomMint, true)
	if err != nil || unverified.Verified {
		t.Fatalf("expected unverified mint with allowUnverified=true to resolve with Verified=false, got %+v err=%v", unverified, err)
	}
}

func TestVault0WrapDecodeSimulateAndDriftDetection(t *testing.T) {
	settings := solana.NewWallet().PublicKey()
	user := solana.NewWallet().PublicKey()
	vault0, _, _ := squads.SmartAccountAddress(settings, 0)
	nvdax := tokensBySymbol["NVDAX"]
	vault0USDC, _ := DeriveATA(vault0, USDCMint, SPLTokenProgramID)
	vault0NVDAx, _ := DeriveATA(vault0, nvdax.Mint, nvdax.TokenProgram)
	dest := solana.NewWallet().PublicKey()

	inner := []squads.Instruction{
		BuildSPLTransferInstruction(vault0USDC, USDCMint, dest, vault0, SPLTokenProgramID, 100_000_000, 6),
	}

	// Verify ExecuteVaultSyncV2 round-trip encoding
	wrapped, err := WrapVault0Transaction(WrapInput{
		SettingsPDA: settings,
		UserSigner:  user,
		FeePayer:    user,
		Vault0:      vault0,
		Inner:       inner,
	})
	if err != nil {
		t.Fatalf("WrapVault0Transaction failed: %v", err)
	}
	decoded, err := squads.DecodeExecuteVaultSyncV2(wrapped.WrappedIx)
	if err != nil {
		t.Fatalf("DecodeExecuteVaultSyncV2 failed: %v", err)
	}
	if decoded.Settings != settings || decoded.Signer != user || decoded.AccountIndex != 0 || len(decoded.Inner) != 1 {
		t.Fatalf("unexpected decoded VaultSync: %+v", decoded)
	}

	// Verify Loyal RPC simulation computes exact -$100 USDC -> +0.724 NVDAx deltas
	rpcMock := &fakeRPC{
		blockhash: solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi"),
		tokens: []chain.Account{
			{Key: vault0USDC, Owner: SPLTokenProgramID},
			{Key: vault0NVDAx, Owner: SPLToken2022ProgramID},
		},
		pre: map[solana.PublicKey]*chain.Account{
			vault0:      {Key: vault0, Owner: SystemProgramID, Lamports: 1_000_000},
			vault0USDC:  {Key: vault0USDC, Owner: SPLTokenProgramID, Data: makeTokenAccountData(USDCMint, vault0, 500_000_000)},
			vault0NVDAx: nil, // ATA didn't exist before swap
		},
		post: map[solana.PublicKey]*chain.Account{
			vault0:      {Key: vault0, Owner: SystemProgramID, Lamports: 1_000_000},
			vault0USDC:  {Key: vault0USDC, Owner: SPLTokenProgramID, Data: makeTokenAccountData(USDCMint, vault0, 400_000_000)},
			vault0NVDAx: {Key: vault0NVDAx, Owner: SPLToken2022ProgramID, Data: makeTokenAccountData(nvdax.Mint, vault0, 72_400_000)},
		},
	}

	report, err := SimulateVault0(context.Background(), rpcMock, WrapInput{
		SettingsPDA: settings,
		UserSigner:  user,
		FeePayer:    user,
		Vault0:      vault0,
		Inner:       inner,
	})
	if err != nil {
		t.Fatalf("SimulateVault0 failed: %v", err)
	}
	if len(report.Deltas) != 2 {
		t.Fatalf("want 2 deltas (-USDC, +NVDAx), got %+v", report.Deltas)
	}
	if report.Deltas[0].Direction != "out" || report.Deltas[0].Symbol != "USDC" || report.Deltas[0].FormattedAmount != "-100" {
		t.Fatalf("unexpected outflow delta: %+v", report.Deltas[0])
	}
	if report.Deltas[1].Direction != "in" || report.Deltas[1].Symbol != "NVDAx" || report.Deltas[1].FormattedAmount != "+0.724" || !report.Deltas[1].VerifiedMint {
		t.Fatalf("unexpected inflow delta: %+v", report.Deltas[1])
	}

	// Drift detection: identical -> false; >0.5% price move -> true
	if HasSimulationDrifted(report.Deltas, report.Deltas, 50) {
		t.Fatal("identical deltas should not flag drift")
	}
	drifted := append([]BalanceDelta(nil), report.Deltas...)
	drifted[1].AmountRaw = "71800000" // -0.83% drop
	if !HasSimulationDrifted(report.Deltas, drifted, 50) {
		t.Fatal("expected -0.83% price move to trigger simulationDrifted")
	}
}
