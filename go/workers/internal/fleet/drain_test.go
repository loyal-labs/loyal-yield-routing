package fleet

import (
	"encoding/binary"
	"math/big"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/solana-foundation/solana-go/v2"
)

func sfFromUint64(v uint64) kamino.ScaledFraction {
	n := new(big.Int).Lsh(new(big.Int).SetUint64(v), kamino.FractionBits)
	var out kamino.ScaledFraction
	b := n.Bytes()
	var buf [16]byte
	copy(buf[16-len(b):], b)
	// big.Int.Bytes() is big-endian; ScaledFraction is little-endian u128.
	for i := range 16 {
		out[i] = buf[15-i]
	}
	return out
}

func testDrainReserve(mint solana.PublicKey, available, borrowed, collateralSupply, depositLimit uint64) kamino.Reserve {
	return kamino.Reserve{
		LiquidityMint:             mint,
		AvailableAmount:           available,
		BorrowedAmountSF:          sfFromUint64(borrowed),
		CollateralMintTotalSupply: collateralSupply,
		DepositLimit:              depositLimit,
		Status:                    0,
		MintDecimals:              6,
	}
}

func TestPlanDrainChunkZeroSpendBoundsAndDustSafety(t *testing.T) {
	usdc := solana.MustPublicKeyFromBase58(USDCMint)
	// ~1.05 exchange rate: total liquidity = 105_000_000_000, collateral supply = 100_000_000_000
	target := testDrainReserve(usdc, 20_000_000_000_000, 0, 20_000_000_000_000, 100_000_000_000_000)

	t.Run("waiting when available below min chunk", func(t *testing.T) {
		source := testDrainReserve(usdc, 1_002, 104_999_998_998, 100_000_000_000, 500_000_000_000)
		plan, err := PlanDrainChunk(source, target, 50_000_000_000, 510_000_000, 510_000_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Status != DrainStatusWaitingLiquidity {
			t.Fatalf("got status %q, want waiting_liquidity", plan.Status)
		}
	})

	t.Run("partial chunk respects headroom and floored deposit", func(t *testing.T) {
		source := testDrainReserve(usdc, 2_000_000_000, 103_000_000_000, 100_000_000_000, 500_000_000_000)
		plan, err := PlanDrainChunk(source, target, 50_000_000_000, 0, 510_000_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Status != DrainStatusReady || plan.FullDrain {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		if plan.DepositLiquidity > plan.SafeAvailable || plan.DepositLiquidity >= source.AvailableAmount {
			t.Fatalf("deposit %d exceeded safeAvailable %d / available %d", plan.DepositLiquidity, plan.SafeAvailable, source.AvailableAmount)
		}
		redeemed, err := source.CollateralToLiquidity(plan.WithdrawCollateral)
		if err != nil {
			t.Fatal(err)
		}
		if plan.DepositLiquidity != redeemed {
			t.Fatalf("depositLiquidity %d != floored redeemed %d", plan.DepositLiquidity, redeemed)
		}
	})

	t.Run("partial drain never leaves sub-dollar dust", func(t *testing.T) {
		// Position is ~$10.50 (10_000_000 collateral at 1.05x). Available is $10.20 (cannot full drain).
		source := testDrainReserve(usdc, 10_200_000, 104_989_800_000, 100_000_000_000, 500_000_000_000)
		plan, err := PlanDrainChunk(source, target, 10_000_000, 0, 5_000_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Status != DrainStatusReady || plan.FullDrain {
			t.Fatalf("unexpected plan: %+v", plan)
		}
		remaining, err := source.CollateralToLiquidity(10_000_000 - plan.WithdrawCollateral)
		if err != nil {
			t.Fatal(err)
		}
		if remaining < drainMinRemainingLiquidityRaw {
			t.Fatalf("remaining liquidity %d < dust floor %d", remaining, drainMinRemainingLiquidityRaw)
		}
	})

	t.Run("full drain withdraws exact collateral when liquidity covers position", func(t *testing.T) {
		source := testDrainReserve(usdc, 60_000_000_000, 45_000_000_000, 100_000_000_000, 500_000_000_000)
		plan, err := PlanDrainChunk(source, target, 50_000_000_000, 0, 510_000_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Status != DrainStatusReady || !plan.FullDrain || plan.WithdrawCollateral != 50_000_000_000 {
			t.Fatalf("expected full drain, got %+v", plan)
		}
	})

	t.Run("target amount caps chunk size", func(t *testing.T) {
		source := testDrainReserve(usdc, 60_000_000_000, 45_000_000_000, 100_000_000_000, 500_000_000_000)
		plan, err := PlanDrainChunk(source, target, 50_000_000_000, 510_000_000, 10_000_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Status != DrainStatusReady || plan.FullDrain || plan.DepositLiquidity > 510_000_000 || plan.DepositLiquidity < 509_999_000 {
			t.Fatalf("unexpected capped chunk: %+v", plan)
		}
	})
}

func TestBuildDrainSameMintRouteRefreshesExtraTargetReserve(t *testing.T) {
	vault := solana.PublicKey{1}
	payer := solana.PublicKey{2}
	primeMarket := solana.PublicKey{3}
	mainMarket := solana.PublicKey{4}
	primeUSDC := solana.PublicKey{5}
	mainUSDC := solana.PublicKey{6}
	mainUSDT := solana.PublicKey{7}
	usdc := solana.MustPublicKeyFromBase58(USDCMint)
	vaultATA, err := deriveATA(vault.String(), usdc.String(), solana.TokenProgramID.String())
	if err != nil {
		t.Fatal(err)
	}
	farmState := solana.PublicKey{8}

	req := KaminoSameMintRouteRequest{
		Vault: vault.String(),
		Payer: payer.String(),
		Source: KaminoPositionAccounts{
			Reserve:                   primeUSDC.String(),
			Market:                    primeMarket.String(),
			LiquidityMint:             usdc.String(),
			CollateralMint:            solana.PublicKey{11}.String(),
			LiquiditySupply:           solana.PublicKey{12}.String(),
			CollateralSupply:          solana.PublicKey{13}.String(),
			LiquidityTokenProgram:     solana.TokenProgramID.String(),
			VaultLiquidityATA:         vaultATA,
			ScopePrices:               solana.PublicKey{14}.String(),
			ObligationDepositReserves: []string{primeUSDC.String()},
		},
		Target: KaminoPositionAccounts{
			Reserve:                   mainUSDC.String(),
			Market:                    mainMarket.String(),
			LiquidityMint:             usdc.String(),
			CollateralMint:            solana.PublicKey{21}.String(),
			LiquiditySupply:           solana.PublicKey{22}.String(),
			CollateralSupply:          solana.PublicKey{23}.String(),
			LiquidityTokenProgram:     solana.TokenProgramID.String(),
			VaultLiquidityATA:         vaultATA,
			ScopePrices:               solana.PublicKey{24}.String(),
			ReserveFarmState:          farmState.String(),
			ObligationDepositReserves: []string{mainUSDT.String()},
		},
		WithdrawCollateralAmount: 500_000_000,
		DepositLiquidityAmount:   510_000_000,
		TargetFarmUserMissing:    true,
	}
	extra := map[string]KaminoPositionAccounts{
		mainUSDT.String(): {
			Reserve:     mainUSDT.String(),
			Market:      mainMarket.String(),
			ScopePrices: solana.PublicKey{24}.String(),
		},
	}

	route, err := BuildDrainSameMintRoute(req, extra, false)
	if err != nil {
		t.Fatalf("BuildDrainSameMintRoute failed: %v", err)
	}
	// Expected sequence:
	// 0: refreshReserve(primeUSDC)
	// 1: refreshReserve(mainUSDC)
	// 2: refreshReserve(mainUSDT)
	// 3: refreshObligation(prime)
	// 4: initObligationFarmsForReserve(mainUSDC)
	// 5: refreshObligation(main, [mainUSDT])
	// 6: withdrawV2(primeUSDC) [Protected]
	// 7: depositV2(mainUSDC) [Protected]
	if len(route) != 8 {
		t.Fatalf("expected 8 instructions, got %d", len(route))
	}
	if route[2].Step != "kamino_refresh_reserve" || route[2].Accounts[0].Address != mainUSDT.String() {
		t.Fatalf("expected extra reserve refresh at index 2 for %s, got %+v", mainUSDT, route[2])
	}
	if route[4].Step != "kamino_init_obligation_farms_for_reserve" {
		t.Fatalf("expected target farm init at index 4, got %s", route[4].Step)
	}
	if route[5].Step != "kamino_refresh_obligation" || len(route[5].Accounts) != 3 || route[5].Accounts[2].Address != mainUSDT.String() {
		t.Fatalf("expected main obligation refresh including mainUSDT, got %+v", route[5].Accounts)
	}
	if !route[6].Protected || route[6].Step != "kamino_withdraw_obligation_collateral_and_redeem_reserve_collateral_v2" {
		t.Fatalf("expected protected withdraw at index 6, got %+v", route[6])
	}
	if !route[7].Protected || route[7].Step != "kamino_deposit_reserve_liquidity_and_obligation_collateral_v2" {
		t.Fatalf("expected protected deposit at index 7, got %+v", route[7])
	}
	// Verify little-endian amounts in instruction data.
	if got := binary.LittleEndian.Uint64(route[6].Data[8:16]); got != 500_000_000 {
		t.Fatalf("withdraw collateral amount = %d, want 500000000", got)
	}
	if got := binary.LittleEndian.Uint64(route[7].Data[8:16]); got != 510_000_000 {
		t.Fatalf("deposit liquidity amount = %d, want 510000000", got)
	}
}

func TestBuildDrainSameMintRouteRefusesBorrowedObligation(t *testing.T) {
	vault := solana.PublicKey{1}
	usdc := solana.MustPublicKeyFromBase58(USDCMint)
	vaultATA, _ := deriveATA(vault.String(), usdc.String(), solana.TokenProgramID.String())
	req := KaminoSameMintRouteRequest{
		Vault: vault.String(),
		Source: KaminoPositionAccounts{
			Reserve:                  solana.PublicKey{5}.String(),
			LiquidityMint:            usdc.String(),
			VaultLiquidityATA:        vaultATA,
			ObligationBorrowReserves: []string{solana.PublicKey{9}.String()},
		},
		Target: KaminoPositionAccounts{
			Reserve:           solana.PublicKey{6}.String(),
			LiquidityMint:     usdc.String(),
			VaultLiquidityATA: vaultATA,
		},
		WithdrawCollateralAmount: 100,
		DepositLiquidityAmount:   100,
	}
	if _, err := BuildDrainSameMintRoute(req, nil, false); err == nil {
		t.Fatal("expected borrowed obligation to be rejected")
	}
}
