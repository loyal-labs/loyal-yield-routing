package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleetexec"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
)

func encodeTestDrainRoutePolicy(t *testing.T, settings solana.PublicKey, seed uint64, vaultIndex uint8, delegate solana.PublicKey) (solana.PublicKey, *chain.Account) {
	t.Helper()
	pda, bump, err := squads.PolicyAddress(settings, seed)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	write := func(value any) {
		if err := binary.Write(&b, binary.LittleEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	b.Write(squads.PolicyDiscriminator[:])
	b.Write(settings[:])
	write(seed)
	write(bump)
	write(uint64(1))
	write(uint64(0))
	write(uint32(1))
	b.Write(delegate[:])
	write(uint8(squads.FullPermissions))
	write(uint16(1))
	write(uint32(0))
	write(uint8(squads.PolicyProgramInteraction))
	write(vaultIndex)
	// Legacy (non-compact) ProgramInteraction layout with 2 KLend constraints:
	// [0] withdraw_obligation_collateral_and_redeem_reserve_collateral_v2
	// [1] deposit_reserve_liquidity_and_obligation_collateral_v2
	write(uint32(2))
	for _, disc := range [][8]byte{kamino.WithdrawV2Discriminator, kamino.DepositV2Discriminator} {
		b.Write(kamino.ProgramID[:])
		write(uint32(0)) // account_constraints
		write(uint32(1)) // data_constraints
		write(uint64(0)) // offset 0
		write(uint8(5))  // Bytes
		write(uint32(8))
		b.Write(disc[:])
		write(uint8(0)) // OpEquals
	}
	write(uint8(0))  // pre_hook
	write(uint8(0))  // post_hook
	write(uint32(0)) // spending_limits
	write(int64(0))  // start
	write(uint8(0))  // no expiration
	b.Write(make([]byte, 32))
	return pda, &chain.Account{
		Key:      pda,
		Owner:    squads.ProgramID,
		Lamports: 2_000_000,
		Data:     b.Bytes(),
	}
}

// Wire-level compile + sign + signature verification test for the zero-spend
// multi-reserve drain transaction shape (RefreshReserve x3 + InitObligationFarm +
// RefreshObligation x2 + Squads ExecuteTransactionSyncV2 WithdrawV2 & DepositV2).
func TestDrainReserveWireCompileAndSignValidation(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 77
	delegatePriv := ed25519.NewKeyFromSeed(seed)
	delegatePub := solana.PublicKeyFromBytes(delegatePriv[32:])

	settings := solana.PublicKey{1, 2, 3}
	const vaultIndex uint8 = 1
	vault, _, err := squads.SmartAccountAddress(settings, vaultIndex)
	if err != nil {
		t.Fatal(err)
	}
	policyPDA, policyAcc := encodeTestDrainRoutePolicy(t, settings, 1, vaultIndex, delegatePub)

	usdc := solana.MustPublicKeyFromBase58(fleet.USDCMint)
	vaultATA, err := spl.AssociatedTokenAddress(vault, usdc, solana.TokenProgramID)
	if err != nil {
		t.Fatal(err)
	}
	primeMarket := solana.PublicKey{10}
	mainMarket := solana.PublicKey{20}
	primeUSDC := solana.PublicKey{11}
	mainUSDC := solana.PublicKey{21}
	mainUSDT := solana.PublicKey{22}
	primeScope := solana.PublicKey{15}
	mainScope := solana.PublicKey{25}
	mainFarm := solana.PublicKey{26}

	sourcePos := fleet.KaminoPositionAccounts{
		Reserve:                   primeUSDC.String(),
		Market:                    primeMarket.String(),
		LiquidityMint:             usdc.String(),
		CollateralMint:            solana.PublicKey{12}.String(),
		LiquiditySupply:           solana.PublicKey{13}.String(),
		CollateralSupply:          solana.PublicKey{14}.String(),
		LiquidityTokenProgram:     solana.TokenProgramID.String(),
		VaultLiquidityATA:         vaultATA.String(),
		ScopePrices:               primeScope.String(),
		ObligationDepositReserves: []string{primeUSDC.String()},
	}
	targetPos := fleet.KaminoPositionAccounts{
		Reserve:                   mainUSDC.String(),
		Market:                    mainMarket.String(),
		LiquidityMint:             usdc.String(),
		CollateralMint:            solana.PublicKey{23}.String(),
		LiquiditySupply:           solana.PublicKey{24}.String(),
		CollateralSupply:          solana.PublicKey{27}.String(),
		LiquidityTokenProgram:     solana.TokenProgramID.String(),
		VaultLiquidityATA:         vaultATA.String(),
		ScopePrices:               mainScope.String(),
		ReserveFarmState:          mainFarm.String(),
		ObligationDepositReserves: []string{mainUSDT.String()},
	}
	extra := map[string]fleet.KaminoPositionAccounts{
		mainUSDT.String(): {
			Reserve:     mainUSDT.String(),
			Market:      mainMarket.String(),
			ScopePrices: mainScope.String(),
		},
	}

	route, err := fleet.BuildDrainSameMintRoute(fleet.KaminoSameMintRouteRequest{
		Vault:                    vault.String(),
		Payer:                    delegatePub.String(),
		Source:                   sourcePos,
		Target:                   targetPos,
		WithdrawCollateralAmount: 485_000_000,
		DepositLiquidityAmount:   510_000_000,
		TargetFarmUserMissing:    true,
	}, extra, false)
	if err != nil {
		t.Fatalf("BuildDrainSameMintRoute failed: %v", err)
	}

	// Build two realistic Kamino-style LUTs containing the market/reserve addresses.
	primeAuth, _ := kamino.LendingMarketAuthority(primeMarket)
	mainAuth, _ := kamino.LendingMarketAuthority(mainMarket)
	tables := []fleet.LookupTable{
		{
			Address:          solana.PublicKey{90}.String(),
			Active:           true,
			UsableAfterSlot:  10,
			LastVerifiedSlot: 100,
			Addresses: []string{
				primeMarket.String(), primeAuth.String(), primeUSDC.String(),
				sourcePos.CollateralMint, sourcePos.LiquiditySupply, sourcePos.CollateralSupply,
				primeScope.String(), usdc.String(),
			},
		},
		{
			Address:          solana.PublicKey{91}.String(),
			Active:           true,
			UsableAfterSlot:  10,
			LastVerifiedSlot: 100,
			Addresses: []string{
				mainMarket.String(), mainAuth.String(), mainUSDC.String(), mainUSDT.String(),
				targetPos.CollateralMint, targetPos.LiquiditySupply, targetPos.CollateralSupply,
				mainScope.String(), mainFarm.String(), solana.SysVarInstructionsPubkey.String(),
				solana.SysVarRentPubkey.String(),
			},
		},
	}

	blockhash := solana.Hash{4, 5, 6}.String()
	prepared, _, err := fleet.WrapAndCompileDrainRoute(
		route,
		delegatePub.String(),
		vaultIndex,
		settings.String(),
		policyPDA.String(),
		policyAcc,
		"",
		nil,
		tables,
		blockhash,
		450_000,
		10_000,
	)
	if err != nil {
		t.Fatalf("WrapAndCompileDrainRoute failed: %v", err)
	}
	if prepared.PacketBytes > fleet.SolanaPacketLimit {
		t.Fatalf("prepared packet %d exceeds Solana limit %d", prepared.PacketBytes, fleet.SolanaPacketLimit)
	}
	if len(prepared.LookupTables) != 2 {
		t.Fatalf("expected 2 LUTs in compiled v0 tx, got %d", len(prepared.LookupTables))
	}

	wire, err := (fleetexec.DelegateSigner{FeePayer: delegatePriv}).SignPreparedRoute(prepared, 500_000_000)
	if err != nil {
		t.Fatalf("SignPreparedRoute failed: %v", err)
	}
	if len(wire.SignedTransaction) > fleet.SolanaPacketLimit {
		t.Fatalf("signed wire %d exceeds Solana limit %d", len(wire.SignedTransaction), fleet.SolanaPacketLimit)
	}

	decoded, err := solana.TransactionFromBytes(wire.SignedTransaction)
	if err != nil {
		t.Fatalf("TransactionFromBytes failed: %v", err)
	}
	if decoded.Message.GetVersion() != solana.MessageVersionV0 {
		t.Fatalf("expected v0 message, got %v", decoded.Message.GetVersion())
	}
	if err := decoded.VerifySignatures(); err != nil {
		t.Fatalf("signed transaction failed signature verification: %v", err)
	}
	if decoded.Message.AccountKeys[0] != delegatePub {
		t.Fatalf("fee payer %s != delegate %s", decoded.Message.AccountKeys[0], delegatePub)
	}
	// 2 ComputeBudget + 3 RefreshReserve + 1 InitFarm + 2 RefreshObligation + 2 Squads ExecuteSyncV2 = 10 instructions.
	if len(decoded.Message.Instructions) != 10 {
		t.Fatalf("expected 10 compiled instructions, got %d", len(decoded.Message.Instructions))
	}
}

func TestRetailDrainReserveGuards(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	var out bytes.Buffer
	err := runRetailOperator(context.Background(), []string{
		"drain-reserve",
		"--settings", solana.PublicKey{1}.String(),
		"--policy", solana.PublicKey{2}.String(),
		"--source-reserve", solana.PublicKey{3}.String(),
		"--target-reserve", solana.PublicKey{4}.String(),
		"--min-chunk-raw", "500",
		"--send",
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "1000000") {
		t.Fatalf("expected --send dust guard error, got: %v", err)
	}

	err = runRetailOperator(context.Background(), []string{
		"drain-reserve",
		"--settings", solana.PublicKey{1}.String(),
		"--policy", solana.PublicKey{2}.String(),
		"--source-reserve", solana.PublicKey{3}.String(),
		"--target-reserve", solana.PublicKey{4}.String(),
		"--send",
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "RETAIL_DELEGATE_KEYPAIR") {
		t.Fatalf("expected missing RETAIL_DELEGATE_KEYPAIR error, got: %v", err)
	}
}
