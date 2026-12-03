package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
)

type DrainStatus string

const (
	DrainStatusReady            DrainStatus = "ready"
	DrainStatusWaitingLiquidity DrainStatus = "waiting_liquidity"
	DrainStatusEmpty            DrainStatus = "empty"

	// Leave at least $1.00 (1,000,000 raw 6-decimal stable units) remaining on any
	// partial withdrawal so KLend never rejects with NetValueRemainingTooSmall.
	drainMinRemainingLiquidityRaw uint64 = 1_000_000
	defaultDrainMaxFeeLamports    uint64 = 1_000_000
	defaultDrainMaxPriorityFee    uint64 = 250_000
)

type DrainReserveRequest struct {
	Settings               string
	VaultIndex             uint8
	PolicyAccount          string
	SetupPolicyAccount     string
	Signer                 string
	SourceReserve          string
	TargetReserve          string
	RemainingTargetRaw     uint64
	MinChunkRaw            uint64
	MaxChunkRaw            uint64
	LookupTableAddrs       []string
	ComputeLimit           uint64
	MaxFeeLamports         uint64
	MaxPriorityMicroLam    uint64
	SkipBaselineSimulation bool
}

type DrainChunkPlan struct {
	Status             DrainStatus `json:"status"`
	SourceCollateral   uint64      `json:"sourceCollateralRaw"`
	RedeemableFull     uint64      `json:"redeemableFullRaw"`
	SourceAvailable    uint64      `json:"sourceAvailableRaw"`
	SafeAvailable      uint64      `json:"safeAvailableRaw"`
	TargetDepositRoom  uint64      `json:"targetDepositRoomRaw"`
	WithdrawCollateral uint64      `json:"withdrawCollateralRaw"`
	DepositLiquidity   uint64      `json:"depositLiquidityRaw"`
	FullDrain          bool        `json:"fullDrain"`
	Reason             string      `json:"reason,omitempty"`
}

type DrainPreparation struct {
	Status                   DrainStatus         `json:"status"`
	Slot                     int64               `json:"slot"`
	Vault                    string              `json:"vault"`
	SourceObligation         string              `json:"sourceObligation"`
	TargetObligation         string              `json:"targetObligation"`
	Plan                     DrainChunkPlan      `json:"plan"`
	ExtraReserves            []string            `json:"extraReserves,omitempty"`
	TargetObligationMissing  bool                `json:"targetObligationMissing,omitempty"`
	SourceFarmUserInit       bool                `json:"sourceFarmUserInit,omitempty"`
	TargetFarmUserInit       bool                `json:"targetFarmUserInit,omitempty"`
	LookupTables             []string            `json:"lookupTables,omitempty"`
	Transaction              PreparedTransaction `json:"-"`
	Simulation               SimulationEvidence  `json:"simulation,omitempty"`
	SimulationLogs           []string            `json:"simulationLogs,omitempty"`
	LastValidBlockHeight     int64               `json:"lastValidBlockHeight,omitempty"`
	ComputeUnits             uint64              `json:"computeUnits,omitempty"`
	PriorityFeeMicroLamports uint64              `json:"priorityFeeMicroLamports,omitempty"`
	FeeLamports              uint64              `json:"feeLamports,omitempty"`
	PacketBytes              int                 `json:"packetBytes,omitempty"`
}

func reserveDepositRoom(r kamino.Reserve) (uint64, error) {
	if (r.Status != 0 && r.Status != 2) || r.EmergencyMode {
		return 0, fmt.Errorf("target reserve is not active (status=%d emergency=%t)", r.Status, r.EmergencyMode)
	}
	totalSF, err := r.TotalLiquiditySF()
	if err != nil {
		return 0, err
	}
	unit := new(big.Int).Lsh(big.NewInt(1), kamino.FractionBits)
	totalCeil := new(big.Int).Add(totalSF, new(big.Int).Sub(unit, big.NewInt(1)))
	totalCeil.Rsh(totalCeil, kamino.FractionBits)
	if !totalCeil.IsUint64() {
		return 0, nil
	}
	used := totalCeil.Uint64()
	if used >= r.DepositLimit {
		return 0, nil
	}
	return r.DepositLimit - used, nil
}

func availableLiquidityHeadroom(available uint64) uint64 {
	if available == 0 {
		return 0
	}
	if available < 10_000 {
		return max(uint64(1), available/10)
	}
	// Reserve 2 bps (minimum 1,000 raw) so interest accrual between read and
	// execution never pushes WithdrawV2 past AvailableAmount.
	return max(uint64(1_000), available/5_000)
}

// PlanDrainChunk computes a zero-spend atomic chunk from sourceReserve to
// targetReserve that never exceeds source available liquidity, never leaves
// KLend dust on a partial withdrawal, and never consumes pre-existing vault ATA
// balances (depositLiquidity is floored at read time while accrual only grows).
func PlanDrainChunk(
	sourceReserve, targetReserve kamino.Reserve,
	sourceCollateral, remainingTargetRaw, minChunkRaw, maxChunkRaw uint64,
) (DrainChunkPlan, error) {
	if minChunkRaw == 0 {
		return DrainChunkPlan{}, errors.New("min chunk must be positive")
	}
	if sourceReserve.LiquidityMint != targetReserve.LiquidityMint {
		return DrainChunkPlan{}, errors.New("source and target reserve liquidity mints differ")
	}
	if (sourceReserve.Status != 0 && sourceReserve.Status != 2) || sourceReserve.EmergencyMode {
		return DrainChunkPlan{}, fmt.Errorf("source reserve is not active (status=%d emergency=%t)", sourceReserve.Status, sourceReserve.EmergencyMode)
	}
	targetRoom, err := reserveDepositRoom(targetReserve)
	if err != nil {
		return DrainChunkPlan{}, err
	}
	sourceAvailable := sourceReserve.AvailableAmount
	headroom := availableLiquidityHeadroom(sourceAvailable)
	safeAvailable := uint64(0)
	if sourceAvailable > headroom {
		safeAvailable = sourceAvailable - headroom
	}
	plan := DrainChunkPlan{
		SourceCollateral:  sourceCollateral,
		SourceAvailable:   sourceAvailable,
		SafeAvailable:     safeAvailable,
		TargetDepositRoom: targetRoom,
	}
	if sourceCollateral == 0 {
		plan.Status = DrainStatusEmpty
		plan.Reason = "source_collateral_zero"
		return plan, nil
	}
	redeemableFull, err := sourceReserve.CollateralToLiquidity(sourceCollateral)
	if err != nil {
		return DrainChunkPlan{}, fmt.Errorf("source redeemable liquidity: %w", err)
	}
	plan.RedeemableFull = redeemableFull
	if redeemableFull == 0 {
		plan.Status = DrainStatusEmpty
		plan.Reason = "source_redeemable_zero"
		return plan, nil
	}
	if targetRoom == 0 {
		plan.Status = DrainStatusWaitingLiquidity
		plan.Reason = "target_deposit_limit_full"
		return plan, nil
	}
	minTargetDeposit, err := targetReserve.MinimumDeposit()
	if err != nil {
		return DrainChunkPlan{}, fmt.Errorf("target minimum deposit: %w", err)
	}

	desired := redeemableFull
	if remainingTargetRaw > 0 && remainingTargetRaw < desired {
		desired = remainingTargetRaw
	}
	if maxChunkRaw > 0 && maxChunkRaw < desired {
		desired = maxChunkRaw
	}
	if targetRoom < desired {
		desired = targetRoom
	}
	if safeAvailable < desired {
		desired = safeAvailable
	}

	// Full drain closes the source deposit cleanly even if redeemableFull is small.
	if desired == redeemableFull && (remainingTargetRaw == 0 || redeemableFull <= remainingTargetRaw) && (maxChunkRaw == 0 || redeemableFull <= maxChunkRaw) {
		if redeemableFull < minTargetDeposit {
			plan.Status = DrainStatusWaitingLiquidity
			plan.Reason = "below_target_minimum_deposit"
			return plan, nil
		}
		plan.Status = DrainStatusReady
		plan.WithdrawCollateral = sourceCollateral
		plan.DepositLiquidity = redeemableFull
		plan.FullDrain = true
		return plan, nil
	}

	// Partial drain must leave >= drainMinRemainingLiquidityRaw in source.
	if redeemableFull <= drainMinRemainingLiquidityRaw {
		plan.Status = DrainStatusWaitingLiquidity
		plan.Reason = "waiting_for_full_drain_liquidity"
		return plan, nil
	}
	maxPartial := redeemableFull - drainMinRemainingLiquidityRaw
	if desired > maxPartial {
		desired = maxPartial
	}
	if desired < minChunkRaw || desired < minTargetDeposit {
		plan.Status = DrainStatusWaitingLiquidity
		if safeAvailable < minChunkRaw {
			plan.Reason = "source_available_below_min_chunk"
		} else if targetRoom < minChunkRaw {
			plan.Reason = "target_deposit_room_below_min_chunk"
		} else {
			plan.Reason = "chunk_below_minimum"
		}
		return plan, nil
	}

	withdrawCollateral, err := sourceReserve.FloorCollateralMinted(desired)
	if err != nil {
		return DrainChunkPlan{}, fmt.Errorf("floor source collateral for chunk: %w", err)
	}
	if withdrawCollateral >= sourceCollateral {
		withdrawCollateral = sourceCollateral - 1
	}
	if withdrawCollateral == 0 {
		plan.Status = DrainStatusWaitingLiquidity
		plan.Reason = "chunk_rounds_to_zero_collateral"
		return plan, nil
	}
	depositLiquidity, err := sourceReserve.CollateralToLiquidity(withdrawCollateral)
	if err != nil {
		return DrainChunkPlan{}, fmt.Errorf("redeemable liquidity for chunk: %w", err)
	}
	if depositLiquidity < minChunkRaw || depositLiquidity < minTargetDeposit || depositLiquidity > safeAvailable || depositLiquidity > targetRoom {
		plan.Status = DrainStatusWaitingLiquidity
		plan.Reason = "rounded_chunk_below_minimum"
		return plan, nil
	}
	remainingRedeemable, err := sourceReserve.CollateralToLiquidity(sourceCollateral - withdrawCollateral)
	if err != nil {
		return DrainChunkPlan{}, fmt.Errorf("remaining source liquidity: %w", err)
	}
	if remainingRedeemable < drainMinRemainingLiquidityRaw {
		plan.Status = DrainStatusWaitingLiquidity
		plan.Reason = "remaining_source_below_dust_floor"
		return plan, nil
	}

	plan.Status = DrainStatusReady
	plan.WithdrawCollateral = withdrawCollateral
	plan.DepositLiquidity = depositLiquidity
	plan.FullDrain = false
	return plan, nil
}

// BuildDrainSameMintRoute constructs a same-mint KLend withdraw + deposit route
// that tolerates obligations holding additional deposit reserves (e.g. dust in
// another reserve on the target market) by refreshing every reserve in both
// obligations' footprints. Borrowed obligations are refused.
func BuildDrainSameMintRoute(
	r KaminoSameMintRouteRequest,
	extraReserves map[string]KaminoPositionAccounts,
	fullDrain bool,
) ([]RouteInstruction, error) {
	if r.Source.LiquidityMint != r.Target.LiquidityMint || r.Source.VaultLiquidityATA != r.Target.VaultLiquidityATA || r.Source.Reserve == r.Target.Reserve || r.WithdrawCollateralAmount == 0 || r.DepositLiquidityAmount == 0 {
		return nil, errors.New("invalid same-mint drain lane or amount")
	}
	if len(r.Source.ObligationBorrowReserves) > 0 || len(r.Target.ObligationBorrowReserves) > 0 {
		return nil, errors.New("drain refuses obligations with active borrows")
	}
	vault, err := solana.PublicKeyFromBase58(r.Vault)
	if err != nil {
		return nil, err
	}
	s, err := bindKLendPDAs(&r.Source, vault)
	if err != nil {
		return nil, err
	}
	t, err := bindKLendPDAs(&r.Target, vault)
	if err != nil {
		return nil, err
	}

	extraKeys := make([]string, 0)
	seenExtra := map[string]bool{}
	for _, addr := range append(append([]string{}, r.Source.ObligationDepositReserves...), r.Target.ObligationDepositReserves...) {
		if addr == r.Source.Reserve || addr == r.Target.Reserve || seenExtra[addr] {
			continue
		}
		seenExtra[addr] = true
		extraKeys = append(extraKeys, addr)
	}
	sort.Strings(extraKeys)

	route := []RouteInstruction{refreshReserve(s), refreshReserve(t)}
	for _, addr := range extraKeys {
		extra, ok := extraReserves[addr]
		if !ok {
			return nil, fmt.Errorf("missing extra obligation reserve identity for %s", addr)
		}
		ix, err := refreshExtraReserve(extra)
		if err != nil {
			return nil, fmt.Errorf("extra reserve %s: %w", addr, err)
		}
		route = append(route, ix)
	}

	protect := func(ix RouteInstruction) RouteInstruction { ix.Protected = true; return ix }

	if r.SourceFarmUserMissing {
		sourceFarm, err := initObligationFarm(r.Payer, s)
		if err != nil {
			return nil, err
		}
		route = append(route, sourceFarm)
	}
	var targetFarm RouteInstruction
	if r.TargetFarmUserMissing {
		if targetFarm, err = initObligationFarm(r.Payer, t); err != nil {
			return nil, err
		}
	}

	route = append(route, refreshObligation(s, false))
	withdraw := protect(withdrawV2(s, r.WithdrawCollateralAmount))
	deposit := protect(depositV2(t, r.DepositLiquidityAmount))

	// Same-market drain shares one obligation: refresh it again after withdraw
	// with the post-withdraw reserve list before deposit.
	if s.LendingMarket == t.LendingMarket {
		if r.TargetObligationMissing {
			return nil, errors.New("same-market drain cannot have a missing target obligation")
		}
		if r.TargetFarmUserMissing {
			route = append(route, targetFarm)
		}
		route = append(route, withdraw)
		postReserves := make([]solana.PublicKey, 0, len(s.reserves))
		for _, reserve := range s.reserves {
			if fullDrain && reserve == s.Reserve {
				continue
			}
			postReserves = append(postReserves, reserve)
		}
		route = append(route, RouteInstructionOf("kamino_refresh_obligation", kamino.RefreshObligation(t.LendingMarket, t.Obligation, postReserves...)))
		route = append(route, deposit)
		return route, nil
	}

	// Cross-market drain: source and target obligations are disjoint accounts.
	if !r.TargetObligationMissing {
		if r.TargetFarmUserMissing {
			route = append(route, targetFarm)
		}
		route = append(route, refreshObligation(t, false), withdraw, deposit)
		return route, nil
	}

	route = append(route, withdraw)
	if r.VaultRentTopUpLamports > 0 {
		payer, err := solana.PublicKeyFromBase58(r.Payer)
		if err != nil {
			return nil, err
		}
		route = append(route, RouteInstructionOf("system_transfer_vault_rent_top_up", spl.SystemTransfer(payer, vault, r.VaultRentTopUpLamports)))
	}
	metadata, err := kamino.UserMetadataAddress(vault)
	if err != nil {
		return nil, err
	}
	route = append(route, protect(initObligation(vault, t, metadata)))
	if r.TargetFarmUserMissing {
		route = append(route, targetFarm)
	}
	route = append(route, RouteInstructionOf("kamino_refresh_obligation", kamino.RefreshObligation(t.LendingMarket, t.Obligation)), deposit)
	return route, nil
}

func refreshExtraReserve(p KaminoPositionAccounts) (RouteInstruction, error) {
	var err error
	parse := func(value string, optional bool) solana.PublicKey {
		if err != nil || (optional && value == "") {
			return solana.PublicKey{}
		}
		key, parseErr := solana.PublicKeyFromBase58(value)
		if parseErr != nil {
			err = fmt.Errorf("invalid KLend account %q: %w", value, parseErr)
		}
		return key
	}
	oracles := kamino.RefreshReserveAccounts{
		Reserve:          parse(p.Reserve, false),
		LendingMarket:    parse(p.Market, false),
		Pyth:             parse(p.PythOracle, true),
		SwitchboardPrice: parse(p.SwitchboardPriceOracle, true),
		SwitchboardTWAP:  parse(p.SwitchboardTWAPOracle, true),
		Scope:            parse(p.ScopePrices, true),
	}
	if err != nil {
		return RouteInstruction{}, err
	}
	return RouteInstructionOf("kamino_refresh_reserve", kamino.RefreshReserve(oracles)), nil
}

// LoadChainLookupTables reads and validates active Address Lookup Tables
// directly from chain without requiring a database lookup catalog.
func LoadChainLookupTables(ctx context.Context, client AccountReader, addresses []string, commitment rpc.CommitmentType, minSlot int64) ([]LookupTable, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	unique := canonicalStrings(addresses)
	slot, accounts, err := ReadAccounts(ctx, client, unique, commitment, minSlot)
	if err != nil {
		return nil, fmt.Errorf("read lookup tables: %w", err)
	}
	tables := make([]LookupTable, 0, len(unique))
	for i, address := range unique {
		account := accounts[i]
		if account == nil || account.Executable || account.Lamports == 0 || account.Owner.String() != altProgram ||
			len(account.Data) < 56 || (len(account.Data)-56)%32 != 0 ||
			binary.LittleEndian.Uint32(account.Data[:4]) != 1 || binary.LittleEndian.Uint64(account.Data[4:12]) != ^uint64(0) {
			return nil, fmt.Errorf("lookup table %s has invalid or deactivated chain data", address)
		}
		lastExtended := binary.LittleEndian.Uint64(account.Data[12:20])
		if slot <= 0 || lastExtended >= uint64(slot) {
			return nil, fmt.Errorf("lookup table %s is not warm at slot %d", address, slot)
		}
		members := make([]string, 0, (len(account.Data)-56)/32)
		for offset := 56; offset < len(account.Data); offset += 32 {
			members = append(members, encodeBase58(account.Data[offset:offset+32]))
		}
		tables = append(tables, LookupTable{
			Address:          address,
			Addresses:        members,
			Active:           true,
			UsableAfterSlot:  int64(lastExtended + 1),
			LastVerifiedSlot: slot,
		})
	}
	return tables, nil
}

func simulateDrainExact(ctx context.Context, client *chain.Client, wire []byte, commitment rpc.CommitmentType, minSlot int64) (SimulationEvidence, []string, error) {
	hash := sha256.Sum256(wire)
	evidence := SimulationEvidence{WireSHA256: hex.EncodeToString(hash[:])}
	floor := uint64(max(minSlot, 0))
	simulated, err := client.Simulate(ctx, wire, rpc.SimulateTransactionOpts{Commitment: commitment, MinContextSlot: &floor})
	var failure *chain.SimulationError
	if errors.As(err, &failure) {
		text, _ := json.Marshal(failure.Err)
		evidence.Slot, evidence.Error = int64(failure.Slot), string(text)
		return evidence, failure.Logs, nil
	}
	if err != nil {
		return evidence, nil, err
	}
	evidence.Slot, evidence.UnitsConsumed, evidence.Succeeded = int64(simulated.Slot), simulated.Units, true
	return evidence, simulated.Logs, nil
}

// WrapAndCompileDrainRoute validates protected instructions against the live
// Squads policy account(s), wraps them in ExecuteTransactionSyncV2, prepends
// compute budget instructions, and compiles a canonical V0 PreparedTransaction.
func WrapAndCompileDrainRoute(
	route []RouteInstruction,
	signer string,
	vaultIndex uint8,
	expectedSettings string,
	policyAccount string,
	routePolicyAcc *chain.Account,
	setupPolicyAccount string,
	setupPolicyAcc *chain.Account,
	tables []LookupTable,
	blockhash string,
	computeLimit uint64,
	priorityFee uint64,
) (PreparedTransaction, []RouteInstruction, error) {
	body, policies, err := wrapSameMintRoute(route, signer, vaultIndex, policyAccount, routePolicyAcc, setupPolicyAccount, setupPolicyAcc)
	if err != nil {
		return PreparedTransaction{}, nil, fmt.Errorf("wrap policy instructions: %w", err)
	}
	if policies.settings != expectedSettings {
		return PreparedTransaction{}, nil, fmt.Errorf("policy settings %s do not match requested settings %s", policies.settings, expectedSettings)
	}
	instructions := append(computeBudgetInstructions(uint32(computeLimit), priorityFee), body...)
	tx, _, err := compileV0Transaction(signer, blockhash, instructions, tables, 1, computeLimit)
	if err != nil {
		return PreparedTransaction{}, nil, fmt.Errorf("compile v0 transaction: %w", err)
	}
	if tx.PacketBytes > SolanaPacketLimit {
		return PreparedTransaction{}, nil, fmt.Errorf("drain transaction packet %d exceeds %d bytes (pass Kamino market LUTs via --lut)", tx.PacketBytes, SolanaPacketLimit)
	}
	fee, err := chain.MessageFee(tx.Message)
	if err != nil {
		return PreparedTransaction{}, nil, fmt.Errorf("message fee: %w", err)
	}
	tx.FeeLamports = fee
	return tx, body, nil
}

func PrepareDrainReserve(ctx context.Context, client *chain.Client, req DrainReserveRequest) (DrainPreparation, error) {
	var out DrainPreparation
	if client == nil {
		return out, errors.New("RPC client is required")
	}
	settingsKey, err := solana.PublicKeyFromBase58(req.Settings)
	if err != nil {
		return out, fmt.Errorf("settings: %w", err)
	}
	if _, err := solana.PublicKeyFromBase58(req.PolicyAccount); err != nil {
		return out, fmt.Errorf("policy: %w", err)
	}
	if req.SetupPolicyAccount != "" {
		if _, err := solana.PublicKeyFromBase58(req.SetupPolicyAccount); err != nil {
			return out, fmt.Errorf("setup policy: %w", err)
		}
	}
	if _, err := solana.PublicKeyFromBase58(req.Signer); err != nil {
		return out, fmt.Errorf("signer: %w", err)
	}
	if _, err := solana.PublicKeyFromBase58(req.SourceReserve); err != nil {
		return out, fmt.Errorf("source reserve: %w", err)
	}
	if _, err := solana.PublicKeyFromBase58(req.TargetReserve); err != nil {
		return out, fmt.Errorf("target reserve: %w", err)
	}
	if req.SourceReserve == req.TargetReserve {
		return out, errors.New("source and target reserves must differ")
	}
	if req.MinChunkRaw == 0 {
		return out, errors.New("min chunk must be positive")
	}
	computeLimit := req.ComputeLimit
	if computeLimit == 0 {
		computeLimit = DefaultComputeLimit
	}
	if computeLimit > DefaultComputeLimit {
		return out, errors.New("compute limit exceeds Solana maximum")
	}
	maxFee := req.MaxFeeLamports
	if maxFee == 0 {
		maxFee = defaultDrainMaxFeeLamports
	}
	maxPriority := req.MaxPriorityMicroLam
	if maxPriority == 0 {
		maxPriority = defaultDrainMaxPriorityFee
	}

	vaultKey, _, err := squads.SmartAccountAddress(settingsKey, req.VaultIndex)
	if err != nil {
		return out, fmt.Errorf("derive vault PDA: %w", err)
	}
	vault := vaultKey.String()
	out.Vault = vault

	_, preliminary, err := ReadAccounts(ctx, client, []string{req.SourceReserve, req.TargetReserve}, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return out, fmt.Errorf("read reserve metadata: %w", err)
	}
	sourcePrelim, err := decodeRouteReserve(preliminary[0], vault)
	if err != nil {
		return out, fmt.Errorf("decode source reserve metadata: %w", err)
	}
	targetPrelim, err := decodeRouteReserve(preliminary[1], vault)
	if err != nil {
		return out, fmt.Errorf("decode target reserve metadata: %w", err)
	}
	if sourcePrelim.Position.LiquidityMint != targetPrelim.Position.LiquidityMint {
		return out, errors.New("source and target reserves do not share the same liquidity mint")
	}
	if sourcePrelim.Position.LiquidityTokenProgram != targetPrelim.Position.LiquidityTokenProgram {
		return out, errors.New("source and target reserves use different token programs")
	}

	addresses := []string{
		req.SourceReserve,
		req.TargetReserve,
		sourcePrelim.Obligation,
		targetPrelim.Obligation,
		sourcePrelim.Position.VaultLiquidityATA,
		req.PolicyAccount,
		vault,
	}
	setupIdx := -1
	if req.SetupPolicyAccount != "" {
		setupIdx = len(addresses)
		addresses = append(addresses, req.SetupPolicyAccount)
	}
	sourceFarmIdx, targetFarmIdx := -1, -1
	if sourcePrelim.FarmUser != "" {
		sourceFarmIdx = len(addresses)
		addresses = append(addresses, sourcePrelim.FarmUser)
	}
	if targetPrelim.FarmUser != "" {
		targetFarmIdx = len(addresses)
		addresses = append(addresses, targetPrelim.FarmUser)
	}

	slot, accounts, err := ReadAccounts(ctx, client, addresses, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return out, fmt.Errorf("read coherent route state: %w", err)
	}
	out.Slot = slot
	out.SourceObligation = sourcePrelim.Obligation
	out.TargetObligation = targetPrelim.Obligation

	sourceDecoded, err := kamino.DecodeReserve(accounts[0])
	if err != nil {
		return out, fmt.Errorf("decode source reserve: %w", err)
	}
	targetDecoded, err := kamino.DecodeReserve(accounts[1])
	if err != nil {
		return out, fmt.Errorf("decode target reserve: %w", err)
	}
	freshSource, err := decodeRouteReserve(accounts[0], vault)
	if err != nil {
		return out, fmt.Errorf("decode fresh source position: %w", err)
	}
	freshTarget, err := decodeRouteReserve(accounts[1], vault)
	if err != nil {
		return out, fmt.Errorf("decode fresh target position: %w", err)
	}

	var sourceCollateral uint64
	if accounts[2] != nil {
		sourceObligation, err := decodeObligation(accounts[2], freshSource.Position.Market, vault, &freshSource.Position)
		if err != nil {
			return out, fmt.Errorf("decode source obligation: %w", err)
		}
		if len(sourceObligation.BorrowReserves()) > 0 {
			return out, errors.New("source obligation has active borrows")
		}
		sourceCollateral = sourceObligation.Collateral(accounts[0].Key)
	}

	targetMissing := accounts[3] == nil
	out.TargetObligationMissing = targetMissing
	if !targetMissing {
		targetObligation, err := decodeObligation(accounts[3], freshTarget.Position.Market, vault, &freshTarget.Position)
		if err != nil {
			return out, fmt.Errorf("decode target obligation: %w", err)
		}
		if len(targetObligation.BorrowReserves()) > 0 {
			return out, errors.New("target obligation has active borrows")
		}
	}

	if accounts[4] == nil || accounts[4].Owner.String() != freshSource.Position.LiquidityTokenProgram {
		return out, errors.New("vault liquidity ATA is missing or token program drifted")
	}
	if _, err := validateVaultTokenAccount(accounts[4], freshSource.Position.LiquidityMint, vault); err != nil {
		return out, fmt.Errorf("validate vault liquidity ATA: %w", err)
	}
	if accounts[5] == nil || accounts[5].Owner != squads.ProgramID {
		return out, errors.New("route policy account is missing or not owned by Squads")
	}
	var setupPolicyAcc *chain.Account
	if setupIdx >= 0 {
		setupPolicyAcc = accounts[setupIdx]
	}
	sourceFarmMissing := sourceFarmIdx >= 0 && accounts[sourceFarmIdx] == nil
	targetFarmMissing := targetFarmIdx >= 0 && accounts[targetFarmIdx] == nil
	out.SourceFarmUserInit = sourceFarmMissing
	out.TargetFarmUserInit = targetFarmMissing

	plan, err := PlanDrainChunk(sourceDecoded, targetDecoded, sourceCollateral, req.RemainingTargetRaw, req.MinChunkRaw, req.MaxChunkRaw)
	if err != nil {
		return out, err
	}
	out.Plan = plan
	out.Status = plan.Status
	if plan.Status != DrainStatusReady {
		return out, nil
	}

	extraAddrs := make([]string, 0)
	seenExtra := map[string]bool{}
	for _, addr := range append(append([]string{}, freshSource.Position.ObligationDepositReserves...), freshTarget.Position.ObligationDepositReserves...) {
		if addr == req.SourceReserve || addr == req.TargetReserve || seenExtra[addr] {
			continue
		}
		seenExtra[addr] = true
		extraAddrs = append(extraAddrs, addr)
	}
	sort.Strings(extraAddrs)
	out.ExtraReserves = extraAddrs
	extraMap := make(map[string]KaminoPositionAccounts, len(extraAddrs))
	if len(extraAddrs) > 0 {
		_, extraAccounts, err := ReadAccounts(ctx, client, extraAddrs, rpc.CommitmentConfirmed, slot)
		if err != nil {
			return out, fmt.Errorf("read extra obligation reserves: %w", err)
		}
		for i, addr := range extraAddrs {
			id, err := DecodeReserveIdentity(extraAccounts[i])
			if err != nil {
				return out, fmt.Errorf("decode extra reserve %s: %w", addr, err)
			}
			extraMap[addr] = id
		}
	}

	var topUp uint64
	if targetMissing {
		rent, err := client.RentExempt(ctx, kamino.ObligationSize)
		if err != nil {
			return out, fmt.Errorf("obligation rent: %w", err)
		}
		emptyRent, err := client.RentExempt(ctx, 0)
		if err != nil {
			return out, fmt.Errorf("empty account rent: %w", err)
		}
		vaultLamports := uint64(0)
		if accounts[6] != nil {
			vaultLamports = accounts[6].Lamports
		}
		if plan.FullDrain && len(freshSource.Position.ObligationDepositReserves) == 1 && freshSource.Position.ObligationDepositReserves[0] == req.SourceReserve && accounts[2] != nil {
			vaultLamports += accounts[2].Lamports
		}
		if topUp, err = vaultRentTopUp(rent, emptyRent, vaultLamports); err != nil {
			return out, err
		}
	}

	routeReq := KaminoSameMintRouteRequest{
		Vault:                    vault,
		Source:                   freshSource.Position,
		Target:                   freshTarget.Position,
		WithdrawCollateralAmount: plan.WithdrawCollateral,
		DepositLiquidityAmount:   plan.DepositLiquidity,
		TargetObligationMissing:  targetMissing,
		SourceFarmUserMissing:    sourceFarmMissing,
		TargetFarmUserMissing:    targetFarmMissing,
		Payer:                    req.Signer,
		VaultRentTopUpLamports:   topUp,
	}
	route, err := BuildDrainSameMintRoute(routeReq, extraMap, plan.FullDrain)
	if err != nil {
		return out, fmt.Errorf("build drain route: %w", err)
	}
	tables, err := LoadChainLookupTables(ctx, client, req.LookupTableAddrs, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return out, err
	}

	hash, lastValidBlockHeight, _, err := client.Blockhash(ctx, rpc.CommitmentFinalized, 0)
	if err != nil {
		return out, fmt.Errorf("blockhash: %w", err)
	}
	blockhash := hash.String()
	out.LastValidBlockHeight = int64(lastValidBlockHeight)

	preview, body, err := WrapAndCompileDrainRoute(
		route, req.Signer, req.VaultIndex, req.Settings,
		req.PolicyAccount, accounts[5], req.SetupPolicyAccount, setupPolicyAcc,
		tables, blockhash, computeLimit, 0,
	)
	if err != nil {
		return out, err
	}
	out.PacketBytes = preview.PacketBytes
	out.LookupTables = preview.LookupTables

	baselineSim, baselineLogs, err := simulateDrainExact(ctx, client, preview.UnsignedWire, rpc.CommitmentConfirmed, slot)
	if err != nil {
		return out, fmt.Errorf("baseline simulation transport error: %w", err)
	}
	out.Simulation = baselineSim
	out.SimulationLogs = baselineLogs
	if !baselineSim.Succeeded {
		return out, fmt.Errorf("baseline simulation failed at slot %d: %s", baselineSim.Slot, baselineSim.Error)
	}

	compute := paddedComputeUnits(baselineSim.UnitsConsumed)
	if compute > computeLimit {
		return out, fmt.Errorf("measured compute %d exceeds limit %d", compute, computeLimit)
	}
	baselineFee := preview.FeeLamports
	priorityFee, err := recentPriorityFee(ctx, client, preview.WritableAccounts)
	if err != nil {
		return out, fmt.Errorf("recent priority fees: %w", err)
	}
	if priorityFee > maxPriority {
		priorityFee = maxPriority
	}
	remainingFeeBudget := uint64(0)
	if baselineFee < maxFee {
		remainingFeeBudget = maxFee - baselineFee
	}
	cappedPriority := uint64(0)
	if remainingFeeBudget <= math.MaxUint64/1_000_000 {
		cappedPriority = remainingFeeBudget * 1_000_000 / compute
	} else {
		cappedPriority = math.MaxUint64
	}
	if priorityFee > cappedPriority {
		priorityFee = cappedPriority
	}

	budgetedIx := append(computeBudgetInstructions(uint32(compute), priorityFee), body...)
	finalTx, _, err := compileV0Transaction(req.Signer, blockhash, budgetedIx, tables, 1, compute)
	if err != nil {
		return out, fmt.Errorf("compile budgeted v0 transaction: %w", err)
	}
	if finalTx.PacketBytes > SolanaPacketLimit {
		return out, fmt.Errorf("budgeted drain transaction packet %d exceeds %d bytes", finalTx.PacketBytes, SolanaPacketLimit)
	}
	fee, err := chain.MessageFee(finalTx.Message)
	if err != nil {
		return out, fmt.Errorf("budgeted message fee: %w", err)
	}
	if fee > maxFee {
		return out, fmt.Errorf("budgeted fee %d exceeds max fee %d lamports", fee, maxFee)
	}
	finalTx.FeeLamports = fee

	finalSim, finalLogs, err := simulateDrainExact(ctx, client, finalTx.UnsignedWire, rpc.CommitmentConfirmed, slot)
	if err != nil {
		return out, fmt.Errorf("budgeted simulation transport error: %w", err)
	}
	out.Simulation = finalSim
	out.SimulationLogs = finalLogs
	if !finalSim.Succeeded || finalSim.Slot <= 0 || finalSim.UnitsConsumed > compute || finalSim.WireSHA256 != finalTx.WireSHA256 {
		return out, fmt.Errorf("budgeted simulation failed at slot %d: %s", finalSim.Slot, finalSim.Error)
	}

	out.Transaction = finalTx
	out.LookupTables = finalTx.LookupTables
	out.ComputeUnits = compute
	out.PriorityFeeMicroLamports = priorityFee
	out.FeeLamports = fee
	out.PacketBytes = finalTx.PacketBytes
	return out, nil
}
