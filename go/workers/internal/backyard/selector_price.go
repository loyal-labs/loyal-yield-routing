package backyard

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
)

type lanePricer struct {
	rpc      *chain.Client
	view     *View
	client   *jupiter.Client
	manifest RouteManifest
	policies installedPolicies
	sol      BudgetPrice
}

func newLanePricer(ctx context.Context, rpc *chain.Client, view *View, client *jupiter.Client, m RouteManifest, slot int64) (lanePricer, error) {
	p := lanePricer{rpc: rpc, view: view, client: client, manifest: m}
	if rpc == nil || view == nil || client == nil || slot <= 0 {
		return p, costOutage(stageInputs, staleHold(leverageReasonCostUnavailable))
	}
	delegate, err := m.delegateKey()
	if err != nil {
		delegate, err = view.delegateKey()
		if err != nil {
			return p, costOutage(stageInputs, err)
		}
		p.manifest.delegate = delegate
	}
	if p.policies, err = observeInstalledPolicies(ctx, rpc, m.vault, delegate, slot); err != nil {
		return p, costOutage(stagePolicies, err)
	}
	if p.sol, err = ObserveNativeSOLBudgetPrice(ctx, rpc, view, slot); err != nil {
		return p, costOutage(stagePrice, err)
	}
	return p, nil
}

func (p lanePricer) networkMicros(message []byte) (usdMicros, error) {
	fee, err := chain.MessageFee(message)
	if err != nil {
		return 0, staleHoldFrom(err, "message_fee_unpriced")
	}
	return p.lamportsMicros(fee)
}

func (p lanePricer) stepNetworkMicros(request StepRequest) (usdMicros, error) {
	delegate, err := p.manifest.delegateKey()
	if err != nil {
		return 0, err
	}
	message, err := compileStepMessageForDelegate(p.manifest.vault, request, delegate)
	if err != nil {
		return 0, err
	}
	return p.networkMicros(message)
}

func (p lanePricer) lamportsMicros(lamports uint64) (usdMicros, error) {
	if p.sol.Decimals != 9 {
		return 0, staleHold("native_sol_decimal_mismatch")
	}
	value, err := p.sol.valueUpper(lamports, nativeSOLBudgetAsset, "11111111111111111111111111111111", p.sol.ObservedSlot)
	return usdMicros(value), err
}

func (p lanePricer) setupMicros(ctx context.Context, route RuntimeRoute, blockhash LatestBlockhash) (usdMicros, error) {
	rent, err := p.rpc.RentExempt(ctx, kamino.ObligationSize)
	if err != nil {
		return 0, staleHoldFrom(err, "initializer_rent_unavailable")
	}
	delegate, err := p.manifest.delegateKey()
	if err != nil {
		return 0, err
	}
	lamports := rent
	if farms := uint64(len(obligationFarms(route, delegate))); farms > 0 {
		farmRent, err := p.rpc.RentExempt(ctx, kamino.FarmUserStateSize)
		if err != nil {
			return 0, staleHoldFrom(err, "initializer_rent_unavailable")
		}
		lamports += farms * farmRent
	}
	r, err := p.manifest.initializationRequest(p.policies, route.Lane, blockhash, rent, 1)
	if err != nil {
		return 0, err
	}
	message, err := p.manifest.compileKaminoInitializationMessage(r)
	if err != nil {
		return 0, err
	}
	fee, err := p.networkMicros(message)
	if err != nil {
		return 0, err
	}
	value, err := p.lamportsMicros(lamports)
	if err != nil {
		return 0, err
	}
	return sumMicros(fee, value)
}

type lanePrices struct {
	collateral, debt, usdc           kamino.ScaledFraction
	collateralDecimals, debtDecimals uint8
	debtBorrowFeeSF                  uint64
}

func batchLanePrices(accounts []ConfirmedAccount, route RuntimeRoute) (lanePrices, error) {
	collateral, err := decodeKaminoReserve(accountAt(accounts, route.Kamino.CollateralReserve), route.Kamino.CollateralMint, route.Kamino)
	if err != nil {
		return lanePrices{}, err
	}
	debt, err := decodeKaminoReserve(accountAt(accounts, route.Kamino.DebtReserve), route.Kamino.DebtMint, route.Kamino)
	if err != nil {
		return lanePrices{}, err
	}
	usdc := debt
	if route.Kamino.DebtMint != fleet.USDCMint {
		if usdc, err = decodeKaminoReserve(accountAt(accounts, usdcReference.DebtReserve), fleet.USDCMint, usdcReference); err != nil {
			return lanePrices{}, err
		}
	}
	if usdc.mintDecimals != 6 {
		return lanePrices{}, staleHold("usdc_reference_metadata_mismatch")
	}
	if err := validateKaminoOracleAge(clockUnixTimestamp(accounts), collateral, debt, usdc); err != nil {
		return lanePrices{}, err
	}
	return lanePrices{collateral: collateral.terms.MarketPriceSF, debt: debt.terms.MarketPriceSF, usdc: usdc.terms.MarketPriceSF,
		collateralDecimals: collateral.mintDecimals, debtDecimals: debt.mintDecimals, debtBorrowFeeSF: debt.terms.BorrowFeeSF}, nil
}

func (p lanePrices) collateralMicros(raw uint64) (usdMicros, error) {
	return centralValue(raw, p.collateralDecimals, p.collateral, p.usdc)
}

func (p lanePrices) debtMicros(raw uint64) (usdMicros, error) {
	return centralValue(raw, p.debtDecimals, p.debt, p.usdc)
}

func centralValue(raw uint64, decimals uint8, price, usdc kamino.ScaledFraction) (usdMicros, error) {
	if raw == 0 {
		return 0, nil
	}
	value, err := valueBetweenTokenRaw(raw, decimals, 6, price, usdc, false)
	if err != nil || value > math.MaxInt64 {
		return 0, staleHoldFrom(err, "invalid_usdc_valuation")
	}
	return usdMicros(value), nil
}

func conversionQuotedOutput(r StepRequest) uint64 {
	switch {
	case r.Swap != nil:
		return r.Swap.QuotedOutputRaw
	case r.Hastra != nil:
		return r.Hastra.OutputRaw
	}
	return 0
}

func conversionFloorOutput(r StepRequest) (uint64, error) {
	var conversion any
	switch {
	case r.Swap != nil:
		conversion = *r.Swap
	case r.Hastra != nil:
		conversion = *r.Hastra
	default:
		return 0, staleHold(leverageReasonCostUnavailable)
	}
	floor, err := stepConversionOutput(conversion)
	if err != nil || floor == 0 || floor > conversionQuotedOutput(r) {
		return 0, staleHoldFrom(err, leverageReasonCostUnavailable)
	}
	return floor, nil
}

func (p lanePricer) priceStep(ctx context.Context, accounts []ConfirmedAccount, route RuntimeRoute, topology []string, slot int64, borrowRaw uint64) (leverageStepCost, error) {
	if borrowRaw == 0 || slot <= 0 {
		return leverageStepCost{}, costOutage(stageInputs, staleHold(leverageReasonCostUnavailable))
	}
	collateral, err := decodeKaminoReserve(accountAt(accounts, route.Kamino.CollateralReserve), route.Kamino.CollateralMint, route.Kamino)
	if err != nil {
		return leverageStepCost{}, costOutage(stageInputs, err)
	}
	debtReserve := accountAt(accounts, route.Kamino.DebtReserve)
	if len(debtReserve.Data) < kaminoReserveConfigOffset+48 {
		return leverageStepCost{}, costOutage(stageInputs, staleHold(leverageReasonCostUnavailable))
	}
	fee, err := kaminoBorrowFeeAtRate(binary.LittleEndian.Uint64(debtReserve.Data[kaminoReserveConfigOffset+40:]), borrowRaw)
	if err != nil {
		return leverageStepCost{}, costOutage(stageInputs, err)
	}
	prices, err := batchLanePrices(accounts, route)
	if err != nil {
		return leverageStepCost{}, costOutage(stagePrice, err)
	}
	st := stepState{route: route, collateral: collateral, slot: uint64(slot), topology: topology, maxSlippageBPS: p.manifest.vault.LeverageSlippageBPS}
	up, _, err := assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, st, stepUp, borrowRaw, borrowRaw, slot)
	if err != nil {
		return leverageStepCost{}, costOutage(stepStage(stageEntryQuote, err), err)
	}
	bought := conversionQuotedOutput(up.Request)
	guaranteed, err := conversionFloorOutput(up.Request)
	if err != nil {
		return leverageStepCost{}, costOutage(stageEntryQuote, err)
	}
	receipts, err := payoffReceiptsForLiquidity(collateral.totalLiquiditySF, collateral.terms.CollateralMintTotalSupply, bought)
	if err != nil {
		return leverageStepCost{}, costOutage(stageExitQuote, err)
	}
	st.topology = []string{route.Kamino.CollateralReserve, route.Kamino.DebtReserve}
	down, _, err := assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, st, stepDown, receipts, bought, slot)
	if err != nil {
		return leverageStepCost{}, costOutage(stepStage(stageExitQuote, err), err)
	}
	var legs leverageStepLegs
	for _, v := range []struct {
		into  *usdMicros
		value func(uint64) (usdMicros, error)
		raw   uint64
	}{
		{&legs.BorrowFeeMicros, prices.debtMicros, fee},
		{&legs.EntryDebtMicros, prices.debtMicros, borrowRaw},
		{&legs.EntryCollateralMicros, prices.collateralMicros, bought},
		{&legs.ExitCollateralMicros, prices.collateralMicros, bought},
		{&legs.ExitDebtMicros, prices.debtMicros, conversionQuotedOutput(down.Request)},
	} {
		if *v.into, err = v.value(v.raw); err != nil {
			return leverageStepCost{}, costOutage(stagePrice, err)
		}
	}
	delegate, err := p.manifest.delegateKey()
	if err != nil {
		return leverageStepCost{}, costOutage(stageNetworkFee, err)
	}
	for _, step := range []StepRequest{up.Request, down.Request} {
		message, err := compileStepMessageForDelegate(p.manifest.vault, step, delegate)
		if err != nil {
			return leverageStepCost{}, costOutage(stageNetworkFee, err)
		}
		micros, err := p.networkMicros(message)
		if err != nil {
			return leverageStepCost{}, costOutage(stageNetworkFee, err)
		}
		if legs.NetworkMicros, err = sumMicros(legs.NetworkMicros, micros); err != nil {
			return leverageStepCost{}, costOutage(stageNetworkFee, err)
		}
	}
	c, err := legs.cost()
	if err != nil {
		return c, costOutage(stageInputs, err)
	}
	quotedTotal := c.TotalMicros
	quotedDownNetwork, err := p.stepNetworkMicros(down.Request)
	if err != nil {
		return c, costOutage(stageNetworkFee, err)
	}
	if guaranteed != bought {
		receipts, err = payoffReceiptsForLiquidity(collateral.totalLiquiditySF, collateral.terms.CollateralMintTotalSupply, guaranteed)
		if err != nil {
			return c, costOutage(stageExitQuote, err)
		}
		down, _, err = assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, st, stepDown, receipts, guaranteed, slot)
		if err != nil {
			return c, costOutage(stepStage(stageExitQuote, err), err)
		}
	}
	exitFloor, err := conversionFloorOutput(down.Request)
	if err != nil {
		return c, costOutage(stageExitQuote, err)
	}
	if legs.EntryCollateralMicros, err = prices.collateralMicros(guaranteed); err != nil {
		return c, costOutage(stagePrice, err)
	}
	legs.ExitCollateralMicros = legs.EntryCollateralMicros
	if legs.ExitDebtMicros, err = prices.debtMicros(exitFloor); err != nil {
		return c, costOutage(stagePrice, err)
	}
	floorDownNetwork, err := p.stepNetworkMicros(down.Request)
	if err != nil {
		return c, costOutage(stageNetworkFee, err)
	}
	legs.NetworkMicros, err = sumMicros(legs.NetworkMicros-quotedDownNetwork, floorDownNetwork)
	if err != nil {
		return c, costOutage(stageNetworkFee, err)
	}
	c, err = legs.cost()
	if err != nil {
		return c, costOutage(stageInputs, err)
	}
	c.QuotedTotalMicros = quotedTotal
	c.purchasedCollateralRaw = bought
	return c, nil
}

func stepStage(quote costStage, err error) costStage {
	var hold *PreSendHold
	if errors.As(err, &hold) {
		switch holdCause(hold) {
		case "step_does_not_compile", "step_over_policy_cap", "step_amounts_invalid", "step_over_key_limit":
			return stageStepBuild
		}
	}
	return quote
}

type entryCost struct {
	EntrySwapCostMicros  usdMicros        `json:"entrySwapLossMicros"`
	ExitSwapCostMicros   usdMicros        `json:"exitSwapLossMicros"`
	NetworkMicros        usdMicros        `json:"networkMicros"`
	SetupMicros          usdMicros        `json:"setupMicros,omitempty"`
	ReleaseNetworkMicros usdMicros        `json:"releaseMicros,omitempty"`
	ReleaseExitMicros    usdMicros        `json:"releaseExitMicros,omitempty"`
	Step                 leverageStepCost `json:"step"`
	TotalMicros          usdMicros        `json:"totalMicros"`
	QuotedTotalMicros    usdMicros        `json:"quotedTotalMicros"`
}

func (p lanePricer) priceEntry(ctx context.Context, o Observation, market LaneEconomics, equity uint64) (MoveQuote, error) {
	return p.priceMove(ctx, o, nil, nil, market, equity)
}

func (p lanePricer) priceMove(ctx context.Context, o Observation, source *Snapshot, keep *heldSettlement, market LaneEconomics, equity uint64) (MoveQuote, error) {
	s := o.Snapshot
	lane := market.Lane
	q := MoveQuote{SourceLane: s.RouteLane, DestinationLane: lane, ObservationID: s.ObservationID, ObservedAt: o.ObservedAt, SampleSlot: s.Slot,
		MinimumIdleRaw: uint64(max(s.VoltrIdleRaw-s.WithdrawalDemandRaw, 0)) + uint64(max(s.SquadsIdleRaw, 0)), ValidThroughSlot: s.Slot + observationLagSlots()}
	if source != nil {
		q.RotateFrom, q.MinimumIdleRaw, q.Keep = source.RouteLane, uint64(laneReleaseLimitRaw(*source)), keep
		if !rotationPair(source.RouteLane, lane) || keep == nil {
			return q, staleHold("invalid_selector_destination")
		}
	}
	if !selectorDestinationLane(lane) || equity == 0 || equity > strategyTwoBridgeLegCapRaw || equity > q.MinimumIdleRaw || s.Slot <= 0 || o.ObservedAt.IsZero() {
		return q, staleHold("invalid_selector_destination")
	}
	route, err := p.manifest.route(lane)
	if err != nil {
		return q, err
	}
	delegate, err := p.manifest.delegateKey()
	if err != nil {
		return MoveQuote{}, err
	}
	slot, accounts, position, err := selectorDestinationAccounts(ctx, p.manifest.vault, p.rpc, p.view, delegate, route, s.Slot)
	if err != nil {
		return q, err
	}
	if position.Obligation != obligationPresent && !earnInitializerLane(lane) {
		return q, staleHold("selector_destination_obligation_absent")
	}
	if slot > q.ValidThroughSlot {
		return q, staleHold("selector_quote_observation_expired")
	}
	prices, err := batchLanePrices(accounts, route)
	if err != nil {
		return q, err
	}
	room, err := kaminoAdditionalDebtRoom(accounts, route)
	if err != nil {
		return q, err
	}
	if value, err := prices.debtMicros(room); err == nil {
		display := uint64(value)
		q.DebtRoomUSDCRaw = &display
	}
	capacity, err := topupDepositRoomUSDC(accounts, route)
	if err != nil {
		return q, err
	}
	equity = min(equity, capacity)
	if equity == 0 || hardLTVBPS(position.LiquidationThresholdBPS, position.MaxLTVBPS()) <= laneCeilingLTVBPS(route.Lane) {
		return q, staleHold("selector_destination_capacity_unavailable")
	}
	q.EquityRaw = int64(equity)
	entry, err := quoteProspectiveJupiter(ctx, p.rpc, p.client, p.manifest, p.policies, Decision{Action: SwapStableToCollateralStep, AmountRaw: int64(equity), StrategyKey: lane}, equity, 0, slot)
	if err != nil {
		return q, err
	}
	bought := entry.Request.QuotedOutputRaw
	guaranteed, err := stepConversionOutput(entry.Request)
	if err != nil || guaranteed <= 1 || guaranteed > bought {
		return q, staleHold("selector_destination_below_deposit_minimum")
	}
	funded := position
	funded.CollateralDepositedRaw, funded.RedeemablePrimeRaw, funded.DebtRaw = 1, guaranteed-1, 0
	depositRoom, err := unleveredEntryCapacityDebtRaw(position, accounts, route)
	if err != nil {
		return q, err
	}
	deposited, err := valueBetweenTokenRaw(guaranteed, position.CollateralDecimals, position.DebtDecimals, position.CollateralPriceSF, position.DebtPriceSF, true)
	if err != nil {
		return q, err
	}
	depositValue, err := prices.collateralMicros(guaranteed)
	if err != nil {
		return q, err
	}
	q.DepositValueRaw = uint64(depositValue)
	rate := prices.debtBorrowFeeSF
	debtLeft, depositLeft := room, depositRoom-min(deposited, depositRoom)
	collateralValue, debtValue := float64(depositValue), 0.0
	years := p.manifest.vault.selectorPolicy().Horizon.Hours() / (365.25 * 24)
	feeTerms := s.MonitorsArmed && approvedVoltrFeeTerms(s)
	var borrows, borrowFees []uint64
	var stepCosts []leverageStepCost
	var walkErr error
	unlevered := p.manifest.vault.selectorPolicy().unleveredEntry(lane)
	level := float64(1)
	if !unlevered {
		level = settledLevel(market, 1, func(level float64) (float64, bool) {
			if n := len(borrows); n > 0 {
				bought, err := valueBetweenTokenRaw(borrows[n-1], position.DebtDecimals, position.CollateralDecimals, position.DebtPriceSF, position.CollateralPriceSF, false)
				if err != nil {
					walkErr = err
					return 0, false
				}
				funded.RedeemablePrimeRaw += bought
				funded.DebtRaw += borrows[n-1] + borrowFees[n-1]
			}
			borrow, err := capacitySizedBorrow(funded, accounts, route, level)
			if err != nil {
				walkErr = err
				return 0, false
			}
			if borrow = min(borrow, kaminoReceiveWithinRoom(debtLeft, rate), depositLeft); borrow < leverageMinimumBorrowRaw {
				return 0, false
			}
			fee, err := kaminoBorrowFeeAtRate(rate, borrow)
			if err != nil {
				walkErr = err
				return 0, false
			}
			debtLeft, depositLeft = debtLeft-min(borrow+fee, debtLeft), depositLeft-borrow
			borrows, borrowFees = append(borrows, borrow), append(borrowFees, fee)
			return float64(funded.DebtRaw + borrow + fee), true
		}, func(level, debt float64) bool {
			n := len(borrows)
			topology := []string{route.Kamino.CollateralReserve, route.Kamino.DebtReserve}
			if n == 1 {
				topology = topology[:1]
			}
			stepCost, err := p.priceStep(ctx, accounts, route, topology, slot, borrows[n-1])
			if err != nil {
				if n == 1 {
					walkErr = err
				}
				return false
			}
			proceeds, err := prices.debtMicros(borrows[n-1])
			if err != nil {
				walkErr = err
				return false
			}
			liability, err := prices.debtMicros(borrows[n-1] + borrowFees[n-1])
			if err != nil {
				walkErr = err
				return false
			}
			if n > 1 {
				keepAPR, errKeep := projectedBorrowAPR(market, debtMintRaw(funded.DebtRaw))
				apr, errStep := projectedBorrowAPR(market, debtMintRaw(debt))
				if !feeTerms || errKeep != nil || errStep != nil ||
					!(upStepGain(market, upStep{CollateralMicros: collateralValue, DebtMicros: debtValue, AddedLiabilityMicros: float64(liability), ProceedsMicros: float64(proceeds), KeepDebtAPR: keepAPR, StepDebtAPR: apr, CostMicros: float64(stepCost.TotalMicros), Years: years, FeeBPS: s.projectedFeeBPS()}) > 0) {
					return false
				}
			}
			collateralValue, debtValue = collateralValue+float64(proceeds), debtValue+float64(liability)
			stepCosts = append(stepCosts, stepCost)
			return true
		})
	}
	if walkErr != nil {
		return q, walkErr
	}
	steps, _ := leverageRungIndex(level)
	q.SpreadUnlevered = steps == 0 && len(borrows) > 0
	q.Unlevered = steps == 0
	var cost entryCost
	if steps > 0 {
		var borrow, fee uint64
		for i := range steps {
			borrow, fee = borrow+borrows[i], fee+borrowFees[i]
			if cost.Step, err = cost.Step.plus(stepCosts[i]); err != nil {
				return q, err
			}
		}
		debt, err := prices.debtMicros(borrow + fee)
		if err != nil {
			return q, err
		}
		proceeds, err := prices.debtMicros(borrow)
		if err != nil {
			return q, err
		}
		q.BorrowReceiveRaw, q.BorrowFeeRaw, q.BorrowValueRaw, q.ProceedsValueRaw = borrow, fee, uint64(debt), uint64(proceeds)
	}

	reserve, err := decodeKaminoReserve(accountAt(accounts, route.Kamino.CollateralReserve), route.Kamino.CollateralMint, route.Kamino)
	if err != nil {
		return q, err
	}
	receipts, err := payoffReceiptsForLiquidity(reserve.totalLiquiditySF, reserve.terms.CollateralMintTotalSupply, bought)
	if err != nil {
		return q, err
	}
	exitSlippage := uint16(0)
	if unlevered {
		exitSlippage = withdrawalMaxSlippageBPS
	}
	exit, _, err := assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, stepState{route: route, collateral: reserve, slot: uint64(slot), topology: []string{route.Kamino.CollateralReserve}, maxSlippageBPS: exitSlippage},
		stepExit, receipts, bought, slot)
	if err != nil {
		return q, err
	}
	boughtValue, err := prices.collateralMicros(bought)
	if err != nil {
		return q, err
	}
	cost.EntrySwapCostMicros = usdMicros(equity) - boughtValue
	cost.ExitSwapCostMicros = boughtValue - usdMicros(conversionQuotedOutput(exit.Request))
	destinationExit, err := exitCostOf(lane, exitCostQuote, bought, uint64(max(boughtValue, 0)), conversionQuotedOutput(exit.Request), prices.collateral, slot, o.ObservedAt)
	if err != nil {
		return q, staleHoldFrom(err, selectorDestinationExitUnpriced)
	}
	q.DestinationExit = &destinationExit
	quotedSwapCost := cost.EntrySwapCostMicros + cost.ExitSwapCostMicros
	quotedExitNetwork, err := p.stepNetworkMicros(exit.Request)
	if err != nil {
		return q, err
	}
	if guaranteed != bought {
		receipts, err = payoffReceiptsForLiquidity(reserve.totalLiquiditySF, reserve.terms.CollateralMintTotalSupply, guaranteed)
		if err != nil {
			return q, err
		}
		exit, _, err = assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, stepState{route: route, collateral: reserve, slot: uint64(slot), topology: []string{route.Kamino.CollateralReserve}, maxSlippageBPS: exitSlippage}, stepExit, receipts, guaranteed, slot)
		if err != nil {
			return q, err
		}
	}
	exitFloor, err := conversionFloorOutput(exit.Request)
	if err != nil {
		return q, err
	}
	cost.EntrySwapCostMicros = usdMicros(equity) - depositValue
	cost.ExitSwapCostMicros = depositValue - usdMicros(exitFloor)
	blockhash := LatestBlockhash{Blockhash: entry.Request.RecentBlockhash, LastValidBlockHeight: entry.Request.LastValidBlockHeight}
	deposit, err := p.manifest.kaminoPacketForRoute(p.policies, OpenRouteStep, kaminoLegDeposit, guaranteed, blockhash, lane)
	if err != nil {
		return q, err
	}
	for _, compile := range []func() ([]byte, error){
		func() ([]byte, error) {
			return compileJupiterMessageForDelegate(p.manifest.vault, entry.Request, delegate)
		},
		func() ([]byte, error) {
			return compileKaminoMessageForDelegate(p.manifest.vault, deposit, delegate)
		},
		func() ([]byte, error) {
			return compileStepMessageForDelegate(p.manifest.vault, exit.Request, delegate)
		},
	} {
		message, err := compile()
		if err != nil {
			return q, err
		}
		micros, err := p.networkMicros(message)
		if err != nil {
			return q, err
		}
		if cost.NetworkMicros, err = sumMicros(cost.NetworkMicros, micros); err != nil {
			return q, err
		}
	}
	if position.Obligation != obligationPresent {
		if cost.SetupMicros, err = p.setupMicros(ctx, route, blockhash); err != nil {
			return q, err
		}
	}
	if source != nil {
		if cost.ReleaseNetworkMicros, err = p.releaseNetworkMicros(ctx, o, *source, equity); err != nil {
			return q, err
		}
		if cost.ReleaseExitMicros, err = releaseExitMicros(*source, equity); err != nil {
			return q, err
		}
	}
	fees, err := sumMicros(cost.NetworkMicros, cost.SetupMicros, cost.ReleaseNetworkMicros, cost.ReleaseExitMicros, cost.Step.TotalMicros)
	if err != nil {
		return q, err
	}
	if cost.TotalMicros = fees + cost.EntrySwapCostMicros + cost.ExitSwapCostMicros; cost.TotalMicros < 0 {
		cost.TotalMicros = 0
	}
	floorExitNetwork, err := p.stepNetworkMicros(exit.Request)
	if err != nil {
		return q, err
	}
	cost.QuotedTotalMicros = max(fees-cost.Step.TotalMicros+cost.Step.QuotedTotalMicros-floorExitNetwork+quotedExitNetwork+quotedSwapCost, 0)
	q.Cost, q.CostRaw = cost, int64(cost.TotalMicros)
	if !q.validBorrow() {
		return q, staleHold("selector_entry_borrow_invalid")
	}
	if q.CostRaw >= q.EquityRaw {
		return q, staleHold("selector_move_cost_exceeds_equity")
	}
	if source == nil && p.manifest.vault.CheckInvestmentExits {
		projected := bought
		for i := range steps {
			projected, err = investmentSum(projected, stepCosts[i].purchasedCollateralRaw)
			if err != nil {
				return q, err
			}
		}
		liability, err := investmentSum(q.BorrowReceiveRaw, q.BorrowFeeRaw)
		if err != nil {
			return q, err
		}
		exit, err := p.priceInvestmentExit(ctx, o, route, accounts, slot, projected, liability)
		q.InvestmentExit = &exit
		if err != nil {
			return q, err
		}
	}
	raw, err := json.Marshal(struct {
		Quote          MoveQuote
		AccountSlot    int64
		AccountsSHA256 string
	}{q, slot, hashConfirmedAccounts(accounts)})
	if err != nil {
		return q, err
	}
	q.EvidenceID = sha256Bytes(raw)
	return q, nil
}

type heldSettlement struct {
	Level              float64 `json:"level"`
	CollateralValueRaw int64   `json:"collateralValueRaw"`
	DebtValueRaw       int64   `json:"debtValueRaw"`
	RateDebtRaw        float64 `json:"rateDebtRaw,omitempty"`
	CostRaw            int64   `json:"costRaw,omitempty"`
}

func (p lanePricer) settleHeld(ctx context.Context, o Observation, s Snapshot, m LaneEconomics) (heldSettlement, error) {
	out := heldSettlement{CollateralValueRaw: s.PositionCollateralValueRaw, DebtValueRaw: s.PositionDebtValueRaw}
	equity := laneEquityRaw(s)
	if equity <= 0 {
		return out, staleHold("selector_release_unpriced")
	}
	out.Level = float64(s.PositionCollateralValueRaw) / float64(equity)
	if !s.MonitorsArmed || !approvedVoltrFeeTerms(s) {
		return out, nil
	}
	years := p.manifest.vault.selectorPolicy().Horizon.Hours() / (365.25 * 24)
	collateral, debt := float64(s.PositionCollateralValueRaw), float64(s.PositionDebtValueRaw)
	var taken uint64
	roomLeft := s.AdditionalDebtRoomRaw
	var rateDebt float64
	var cost leverageStepCost
	var walkErr error
	from := heldFromLevel(s)
	level := settledLevel(m, from, func(level float64) (float64, bool) { return heldRungDebt(s, level) }, func(level, rung float64) bool {
		desired := leverageDesiredRaw(s, level)
		if desired < taken+leverageMinimumBorrowRaw {
			return false
		}
		raw := min(desired-taken, kaminoReceiveWithinRoom(roomLeft, s.BorrowFeeRate))
		if raw < leverageMinimumBorrowRaw {
			return false
		}
		fee, err := kaminoBorrowFeeAtRate(s.BorrowFeeRate, raw)
		if err != nil {
			return false
		}
		proceeds, errProceeds := capacityBorrowExpectedUSDC(s, raw, false)
		liability, errDebt := capacityBorrowExpectedUSDC(s, raw+fee, true)
		keepAPR, errKeep := math.Log1p(m.CurrentBorrowAPY), error(nil)
		if taken > 0 {
			keepAPR, errKeep = projectedBorrowAPR(m, debtMintRaw(rateDebt))
		}
		apr, errRate := projectedBorrowAPR(m, debtMintRaw(rung))
		if walkErr = errors.Join(errProceeds, errDebt, errKeep, errRate); walkErr != nil {
			return false
		}
		route, err := p.manifest.route(s.RouteLane)
		if err != nil || o.routeBatch == nil {
			walkErr = costOutage(stageInputs, staleHold(leverageReasonCostUnavailable))
			return false
		}
		topology := []string{route.Kamino.CollateralReserve, route.Kamino.DebtReserve}
		if taken == 0 {
			if topology, err = observedObligationTopology(o.routeBatch.Accounts, route); err != nil {
				walkErr = costOutage(stageInputs, err)
				return false
			}
		}
		step, err := p.priceStep(ctx, o.routeBatch.Accounts, route, topology, s.Slot, raw)
		if err != nil {
			walkErr = err
			return false
		}
		if !(upStepGain(m, upStep{CollateralMicros: collateral, DebtMicros: debt, AddedLiabilityMicros: float64(liability), ProceedsMicros: float64(proceeds), KeepDebtAPR: keepAPR, StepDebtAPR: apr, CostMicros: float64(step.TotalMicros), Years: years, FeeBPS: s.projectedFeeBPS()}) > 0) {
			return false
		}
		if cost, err = cost.plus(step); err != nil {
			walkErr = err
			return false
		}
		collateral, debt = collateral+float64(proceeds), debt+float64(liability)
		taken, roomLeft, rateDebt = taken+raw, roomLeft-min(raw+fee, roomLeft), rung
		return true
	})
	if walkErr != nil {
		return out, walkErr
	}
	if level > from {
		out = heldSettlement{Level: level, CollateralValueRaw: int64(collateral), DebtValueRaw: int64(debt), RateDebtRaw: rateDebt, CostRaw: int64(max(cost.TotalMicros, 0))}
	}
	return out, nil
}

// heldExitValuationMaxAccounts asks Jupiter for full multi-venue market depth
// when valuing an entire holding for NAV. Valuation quotes are never compiled
// into a single swap transaction (actual sales slice under ProtectExecution).
const heldExitValuationMaxAccounts = 64

func (p lanePricer) priceHeldExit(ctx context.Context, b heldExitBasis, slot int64, at time.Time) (ExitCost, error) {
	at = time.Now().UTC()
	if p.client == nil || b.heldRaw == 0 {
		return ExitCost{}, staleHold("exit_quote_unavailable")
	}
	route := b.st.route
	source, destination, _, _, err := jupiterEdgeForRoute(p.manifest.vault, SwapCollateralToStableStep, route.Lane)
	if err != nil || destination != fleet.USDCMint {
		return ExitCost{}, staleHoldFrom(err, "exit_quote_unavailable")
	}
	request := jupiter.QuoteRequest{InputMint: source, OutputMint: destination, Amount: b.heldRaw, SlippageBPS: jupiterMaxSlippageBPS, MaxAccounts: heldExitValuationMaxAccounts, InstructionVersion: "V2"}
	if l, ok := findEarnLane(route.Lane); ok {
		request.Dexes = l.jupiterDexes
	}
	quote, err := p.client.Quote(ctx, request)
	if err != nil {
		return ExitCost{}, err
	}
	out, _, err := validateJupiterValuationQuote(p.manifest.vault, quote, SwapCollateralToStableStep, b.heldRaw, route.Lane, jupiterMaxSlippageBPS)
	if err != nil {
		return ExitCost{}, err
	}
	if quote.ContextSlot == 0 || slot <= 0 || quote.ContextSlot > uint64(slot)+uint64(min(observationLagSlots(), adaptorMaxReportAgeSlots)) || quote.ContextSlot < uint64(slot) && uint64(slot)-quote.ContextSlot > uint64(min(observationLagSlots(), adaptorMaxReportAgeSlots)) {
		return ExitCost{}, staleHold("exit_quote_slot_unavailable")
	}
	cost, err := exitCostOf(route.Lane, exitCostQuote, b.heldRaw, b.markValue, out, b.mark, int64(quote.ContextSlot), at)
	if err == nil {
		cost.scope = &exitQuoteScope{vault: p.manifest.vault.squads, manifest: p.manifest.SHA256, usdc: b.usdc, path: source + ":" + destination}
	}
	return cost, err
}

func releaseExitMicros(source Snapshot, equity uint64) (usdMicros, error) {
	rel := newSourceRelease(source, int64(min(equity, math.MaxInt64)))
	if rel == nil || !source.netKnown(time.Now()) || source.PositionCollateralRaw <= 0 || source.PositionCollateralValueRaw < 0 {
		return 0, staleHold("selector_release_unpriced")
	}
	released := new(big.Int).Mul(big.NewInt(source.PositionCollateralValueRaw), big.NewInt(rel.CollateralRaw-rel.CollateralTargetRaw))
	released.Quo(released, big.NewInt(source.PositionCollateralRaw))
	if !released.IsUint64() {
		return 0, staleHold("selector_release_unpriced")
	}
	cost, err := ExitCost{BPS: source.ExitCostBPS}.liabilityRaw(released.Uint64())
	if err != nil || cost > math.MaxInt64 {
		return 0, staleHold("selector_release_unpriced")
	}
	return usdMicros(cost), nil
}

func (p lanePricer) releaseNetworkMicros(ctx context.Context, o Observation, source Snapshot, equity uint64) (usdMicros, error) {
	if o.routeBatch == nil || equity > math.MaxInt64 {
		return 0, staleHold("selector_release_unpriced")
	}
	rel := newSourceRelease(source, int64(equity))
	if rel == nil {
		return 0, staleHold("selector_release_unpriced")
	}
	route, err := p.manifest.route(source.RouteLane)
	if err != nil {
		return 0, err
	}
	st, err := readStepState(p.manifest.vault, o.routeBatch.Accounts, route, source.Slot)
	if err != nil {
		return 0, err
	}
	var steps []StepRequest
	if rel.DebtRaw > rel.DebtTargetRaw {
		d := Decision{Action: DeleverRouteStep, Reason: rotateRepayReason, AmountRaw: rel.DebtRaw - rel.DebtTargetRaw, StrategyKey: source.RouteLane}
		repay, _ := stepDownRepay(source, d)
		if headroom := stepLegCap(route).headroom(); headroom.exceeded(repay) {
			repay = headroom.raw
		}
		plan, err := planDownStep(source, d, st, repay)
		if err != nil {
			return 0, err
		}
		step, _, err := assembleStep(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, st, stepDown, plan.withdrawReceiptsRaw, plan.convertCollateralRaw, source.Slot)
		if err != nil {
			return 0, err
		}
		steps = append(steps, step.Request)
	}
	d := Decision{Action: DeleverRouteStep, Reason: rotateWithdrawReason, AmountRaw: rel.CollateralRaw - rel.CollateralTargetRaw, StrategyKey: source.RouteLane}
	step, _, err := releaseLeg(ctx, p.rpc, p.view, p.client, p.manifest, p.policies, o.routeBatch.Accounts, st, source, d)
	if err != nil {
		return 0, err
	}
	steps = append(steps, step.Request)
	delegate, err := p.manifest.delegateKey()
	if err != nil {
		return 0, err
	}
	var total usdMicros
	for _, request := range steps {
		message, err := compileStepMessageForDelegate(p.manifest.vault, request, delegate)
		if err != nil {
			return 0, err
		}
		micros, err := p.networkMicros(message)
		if err != nil {
			return 0, err
		}
		if total, err = sumMicros(total, micros); err != nil {
			return 0, err
		}
	}
	return total, nil
}
