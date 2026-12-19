package backyard

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/policy"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/anchor"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/voltr"
	"github.com/solana-foundation/solana-go/v2"
)

func vaultPolicy(v *Vault, constraints ...squads.InstructionConstraintView) squads.Policy {
	return squads.Policy{VaultIndex: v.SquadsIndex, Constraints: constraints}
}

type policyKey struct {
	lane   string
	action Action
	leg    kaminoLeg
	family BasicPolicyFamily
	swaps  string
	hastra string
}

type conversion struct{ from, to string }

var kaminoLegs = []kaminoLeg{kaminoLegDeposit, kaminoLegWithdraw, kaminoLegBorrow, kaminoLegRepay}

func backyardPolicies(v *Vault) (map[policyKey]squads.Policy, error) {
	out := map[policyKey]squads.Policy{}
	var first error
	add := func(key policyKey, policy squads.Policy, err error) {
		if err != nil && first == nil {
			first = fmt.Errorf("%+v: %w", key, err)
		}
		out[key] = policy
	}
	for _, route := range lanesWithPolicy(v, policyAuto) {
		auto, err := autoPolicy(v, route)
		add(policyKey{lane: route.Lane}, auto, err)
	}
	conversions, err := hastraPolicy(v)
	add(policyKey{hastra: hastraName()}, conversions, err)
	for _, family := range []BasicPolicyFamily{BasicCollateralLifecycle, BasicDebtLifecycle, BasicSwapRoutesA, BasicSwapRoutesB} {
		policy, err := basicPolicy(v, family)
		add(policyKey{family: family}, policy, err)
	}
	if v.RenewTermDebt {
		route, err := v.route(autoAUTOWYLDSLane)
		if err != nil {
			return nil, err
		}
		policy, err := termRolloverPolicy(v, route)
		add(termRolloverPolicyKey, policy, err)
	}
	for _, route := range lanesWithPolicy(v, policyBasic) {
		policy, err := initializerPolicy(v, route)
		add(policyKey{lane: route.Lane, action: InitializeKaminoObligation}, policy, err)
	}
	for _, route := range lanesWithPolicy(v, policySplit) {
		for _, leg := range kaminoLegs {
			policy, err := kaminoLegPolicy(v, route, leg)
			add(policyKey{lane: route.Lane, leg: leg}, policy, err)
		}
	}
	catalog, err := catalogSwapEdges(v)
	if err != nil {
		return nil, err
	}
	for i, edges := range catalog {
		add(policyKey{swaps: swapsName(catalogSwaps[i])}, swapPolicy(v, edges...), nil)
	}
	for action, policy := range bridgePolicies(v) {
		add(policyKey{action: action}, policy, nil)
	}
	return out, first
}

// PerformanceFeePolicy is shared by governance installation and worker readback.
func PerformanceFeePolicy(vault string, weeklyCapRaw int64) (squads.Policy, error) {
	if vault != looping.Name || weeklyCapRaw <= 0 || weeklyCapRaw > loopingWeeklyFeeMaxRaw {
		return squads.Policy{}, fmt.Errorf("invalid Looping fee policy cap or vault")
	}
	v := looping
	pin := squads.Pin
	transfer := spl.TransferCheckedAllowed(solana.TokenProgramID, spl.TransferAllowed{Source: pin(solanaKey(v.cash)), Mint: pin(solanaKey(fleet.USDCMint)), Destination: pin(solanaKey(loopingTreasuryUSDC)), Authority: pin(solanaKey(v.squads))}, 6,
		squads.DataU64(spl.TransferCheckedAmountOffset, squads.OpGreaterThan, 0), squads.DataU64(spl.TransferCheckedAmountOffset, squads.OpLessThanOrEqualTo, uint64(weeklyCapRaw)))
	p := vaultPolicy(v, transfer)
	p.SpendingLimits = []squads.SpendingLimitView{{Mint: solanaKey(fleet.USDCMint), Period: squads.PeriodWeekly, MaxPerPeriod: uint64(weeklyCapRaw)}}
	return p, nil
}

func installedFeePolicy(ctx context.Context, rpc *chain.Client, v *Vault, delegate publicKey, slot, cap int64) (squads.Installed, error) {
	if err := validateDelegateKey(delegate); err != nil {
		return squads.Installed{}, err
	}
	literal, err := PerformanceFeePolicy(v.Name, cap)
	if err != nil {
		return squads.Installed{}, err
	}
	policies, err := squads.Policies(ctx, rpc, solanaKey(backyardSettings), uint64(slot))
	if err != nil {
		return squads.Installed{}, unavailable(err)
	}
	found, n := squads.FindPolicy(policies, solanaKey(backyardSettings), solana.PublicKey(delegate), literal)
	if n != 1 {
		return squads.Installed{}, staleHold("looping_fee_policy_not_unique")
	}
	return found, nil
}

func PolicyLiteral(vault, name string) (squads.Policy, error) {
	v, err := findVault(vault)
	if err != nil {
		return squads.Policy{}, err
	}
	literals, err := backyardPolicies(v)
	if err != nil {
		return squads.Policy{}, err
	}
	var names []string
	for key, literal := range literals {
		if key.String() == name {
			return literal, nil
		}
		names = append(names, key.String())
	}
	slices.Sort(names)
	return squads.Policy{}, fmt.Errorf("no Backyard policy %q; there are %q", name, names)
}

func (l kaminoLeg) String() string {
	return map[kaminoLeg]string{kaminoLegDeposit: "deposit", kaminoLegWithdraw: "withdraw", kaminoLegBorrow: "borrow", kaminoLegRepay: "repay"}[l]
}

func (k policyKey) String() string {
	switch {
	case k.hastra != "":
		return k.hastra + " hastra"
	case k.swaps != "":
		return k.swaps + " swap"
	case k.family != "":
		return string(k.family)
	case k.leg != 0:
		return fmt.Sprintf("%s %s", k.lane, k.leg)
	case k.lane == "":
		return string(k.action)
	case k.action != "":
		return fmt.Sprintf("%s %s", k.lane, k.action)
	default:
		return k.lane
	}
}

type installedPolicies map[policyKey]installedPolicy

type installedPolicy struct {
	squads.Installed
	matches int
}

func observeInstalledPolicies(ctx context.Context, rpc *chain.Client, v *Vault, delegate publicKey, minSlot int64) (installedPolicies, error) {
	if err := validateDelegateKey(delegate); err != nil {
		return nil, err
	}
	installed, err := squads.Policies(ctx, rpc, solanaKey(backyardSettings), uint64(max(minSlot, 0)))
	if err != nil {
		return nil, unavailable(err)
	}
	return findInstalledPolicies(v, delegate, installed)
}

func findInstalledPolicies(v *Vault, delegate publicKey, installed []squads.Installed) (installedPolicies, error) {
	if err := validateDelegateKey(delegate); err != nil {
		return nil, err
	}
	literals, err := backyardPolicies(v)
	if err != nil {
		return nil, err
	}
	out := installedPolicies{}
	for key, literal := range literals {
		found, matches := squads.FindPolicy(installed, solanaKey(backyardSettings), solana.PublicKey(delegate), literal)
		out[key] = installedPolicy{found, matches}
	}
	return out, nil
}

func (p installedPolicies) account(key policyKey) (string, error) {
	switch p[key].matches {
	case 1:
		return p[key].Account.String(), nil
	case 0:
		return "", staleHold(key.String() + " policy not installed")
	default:
		return "", staleHold(key.String() + " policy installed twice")
	}
}

func kaminoPolicyLeg(route RuntimeRoute, leg kaminoLeg) (key policyKey, constraint byte) {
	switch {
	case autoRoute(route.Lane):
		return policyKey{lane: route.Lane}, map[kaminoLeg]byte{kaminoLegDeposit: policy.LoopDeposit, kaminoLegWithdraw: policy.LoopWithdraw,
			kaminoLegBorrow: policy.LoopBorrow, kaminoLegRepay: policy.LoopRepay}[leg]
	case basicLane(route.Lane) && (leg == kaminoLegDeposit || leg == kaminoLegWithdraw):
		return policyKey{family: BasicCollateralLifecycle}, map[kaminoLeg]byte{kaminoLegDeposit: basicDeposit, kaminoLegWithdraw: basicWithdraw}[leg]
	case basicLane(route.Lane):
		return policyKey{family: BasicDebtLifecycle}, map[kaminoLeg]byte{kaminoLegBorrow: basicBorrow, kaminoLegRepay: basicRepay}[leg]
	default:
		return policyKey{lane: route.Lane, leg: leg}, splitLeg
	}
}

func initializerPolicyLeg(lane string) (key policyKey, constraint byte) {
	if autoRoute(lane) {
		return policyKey{lane: lane}, policy.LoopInitialize
	}
	return policyKey{lane: lane, action: InitializeKaminoObligation}, splitLeg
}

func jupiterPolicyLeg(v *Vault, lane string, action Action) (policyKey, byte, error) {
	switch {
	case catalogJupiterRoute(lane):
		edge, err := catalogEdge(action, lane)
		return policyKey{swaps: swapsName(edge.swaps)}, edge.leg, err
	case basicLane(lane):
		_, _, source, _, err := jupiterEdgeForRoute(v, action, lane)
		if err != nil {
			return policyKey{}, 0, err
		}
		family := BasicSwapRoutesB
		if source == v.cash {
			family = BasicSwapRoutesA
		}
		l, _ := findEarnLane(lane)
		return policyKey{family: family}, l.basicSwapLeg, nil
	default:
		return policyKey{}, 0, fmt.Errorf("lane %q has no Jupiter policy for %s", lane, action)
	}
}

func autoPolicy(v *Vault, route RuntimeRoute) (squads.Policy, error) {
	k := route.Kamino
	out, err := policy.LoopConstraints(kaminoKey(k.Vault), kaminoKey(k.Market), kaminoKey(k.CollateralReserve), kaminoKey(k.CollateralMint),
		kaminoKey(route.CollateralTokenProgram), kaminoKey(k.DebtMint), kaminoKey(route.DebtTokenProgram))
	return vaultPolicy(v, out[:]...), err
}

const (
	basicDeposit = iota
	basicWithdraw
	basicCollateralLegs
)

const (
	basicBorrow = iota
	basicRepay
	basicDebtLegs
)

const (
	basicSwapONycPrime = iota
	basicSwapSyrup
	basicSwapLegs
)

func basicPolicy(v *Vault, family BasicPolicyFamily) (squads.Policy, error) {
	route := func(lane string) RuntimeRoute { r, _ := v.route(lane); return r }
	onre, prime, maple := route(onreONycUSDC), route(PrimeUSDCLaneID), route(MapleSyrupUSDCLaneID)
	basicLanes := []RuntimeRoute{onre, prime, maple}
	pinnedLanes := func(field func(RuntimeRoute) string) squads.Slot {
		addresses := make([]string, len(basicLanes))
		for i, lane := range basicLanes {
			addresses[i] = field(lane)
		}
		return pinned(addresses...)
	}
	switch family {
	case BasicCollateralLifecycle:
		leg := vaultCollateral(v, pinnedLanes(func(r RuntimeRoute) string { return r.Kamino.CollateralReserve }),
			pinnedLanes(func(r RuntimeRoute) string { return r.CollateralCustody }))
		var out [basicCollateralLegs]squads.InstructionConstraintView
		out[basicDeposit] = kamino.DepositV2Allowed(leg, squads.Unpinned)
		out[basicWithdraw] = kamino.WithdrawV2Allowed(leg, squads.Unpinned)
		return vaultPolicy(v, out[:]...), nil
	case BasicDebtLifecycle:
		leg := vaultDebt(v, pinnedLanes(func(r RuntimeRoute) string { return r.Kamino.Market }),
			pinned(v.cash, route(primePRIMEUSDSTemplate.Lane).DebtCustody, route(autoAUTOPYUSDTemplate.Lane).DebtCustody))
		var out [basicDebtLegs]squads.InstructionConstraintView
		out[basicBorrow] = kamino.BorrowV2Allowed(leg, squads.Unpinned)
		out[basicRepay] = kamino.RepayV2Allowed(leg, squads.Unpinned)
		return vaultPolicy(v, out[:]...), nil
	case BasicSwapRoutesA, BasicSwapRoutesB:
		usdc := []swapAsset{usdcAsset(v)}
		collaterals := [basicSwapLegs][]swapAsset{{collateralAsset(onre), collateralAsset(prime)}, {collateralAsset(maple)}}
		var out [basicSwapLegs]squads.InstructionConstraintView
		for leg := range out {
			if family == BasicSwapRoutesA {
				out[leg] = vaultSwap(v, usdc, collaterals[leg])
			} else {
				out[leg] = vaultSwap(v, collaterals[leg], usdc)
			}
		}
		return vaultPolicy(v, out[:]...), nil
	default:
		return squads.Policy{}, fmt.Errorf("unknown basic policy family %q", family)
	}
}

const splitLeg = 0

func kaminoLegPolicy(v *Vault, route RuntimeRoute, leg kaminoLeg) (squads.Policy, error) {
	collateral, debt := kaminoRouteAccounts(route, func(address string) squads.Slot { return squads.Pin(kaminoKey(address)) })
	amount := squads.DataU64(kamino.AmountOffset, squads.OpLessThanOrEqualTo, bridgeCapRaw)
	switch leg {
	case kaminoLegDeposit:
		return vaultPolicy(v, kamino.DepositV2Allowed(collateral, squads.Pinned, amount)), nil
	case kaminoLegWithdraw:
		return vaultPolicy(v, kamino.WithdrawV2Allowed(collateral, squads.Pinned, amount)), nil
	case kaminoLegBorrow:
		return vaultPolicy(v, kamino.BorrowV2Allowed(debt, squads.Pinned, amount)), nil
	case kaminoLegRepay:
		return vaultPolicy(v, kamino.RepayV2Allowed(debt, squads.Pinned, amount)), nil
	default:
		return squads.Policy{}, fmt.Errorf("unknown KLend leg %d", leg)
	}
}

func termRolloverPolicy(v *Vault, route RuntimeRoute) (squads.Policy, error) {
	k := route.Kamino
	pin := func(address string) squads.Slot { return squads.Pin(kaminoKey(address)) }
	accounts := kamino.ObligationConfig[squads.Slot]{Owner: pin(k.Vault), Obligation: pin(k.Obligation), BorrowReserve: pin(k.DebtReserve), LendingMarket: pin(k.Market)}
	var out []squads.InstructionConstraintView
	for _, write := range termRolloverWrites {
		out = append(out, kamino.UpdateObligationConfigAllowed(accounts, write))
	}
	return vaultPolicy(v, out...), nil
}

// termRolloverWrites are the rollover policy's constraints by index: a renewal
// arms consent with 0..3 and disarms it with 4.
var termRolloverWrites = [...]kamino.ConfigWrite{kamino.MaxBorrowRate(renewMaxRateBPS), kamino.MinDebtTerm(renewMinTermSeconds),
	kamino.RolloverWindow(renewWindowDays), kamino.EnableRollover(true), kamino.EnableRollover(false)}

const termRolloverDisarm = 4

var termRolloverPolicyKey = policyKey{lane: autoAUTOWYLDSLane, action: KaminoTermRollover}

func initializerPolicy(v *Vault, route RuntimeRoute) (squads.Policy, error) {
	constraint, err := obligationInitAllowed(route)
	return vaultPolicy(v, constraint), err
}

var catalogSwaps = [][]conversion{
	{{"USDC", "ONyc"}, {"USDC", "PRIME"}},
	{{"USDC", "USDe"}, {"USDS", "ONyc"}},
	{{"PRIME", "USDC"}, {"PRIME", "USDS"}},
	{{"USDC", "USDG"}, {"USDC", "PYUSD"}},
	{{"PYUSD", "PRIME"}, {"PYUSD", "syrupUSDC"}},
	{{"PYUSD", "AUTO"}, {"PYUSD", "USDe"}},
	{{"PRIME", "USDG"}, {"PRIME", "PYUSD"}},
	{{"USDe", "USDG"}, {"USDe", "PYUSD"}},
	{{"PYUSD", "USDC"}, {"PYUSD", "USDS"}},
	{{"USDS", "PRIME"}, {"USDS", "syrupUSDC"}},
	{{"USDe", "USDC"}, {"USDe", "USDS"}},
	{{"USDC", "USDS"}, {"USDG", "PYUSD"}},
	{{"USDS", "USDC"}, {"PYUSD", "USDG"}},
	{{"USDC", "AUTO"}, {"AUTO", "USDC"}, {"AUTO", "PYUSD"}},
}

func catalogSwapEdges(v *Vault) ([][]swapEdge, error) {
	assets, err := routeSwapAssets(v)
	if err != nil {
		return nil, err
	}
	out := make([][]swapEdge, len(catalogSwaps))
	for i, policy := range catalogSwaps {
		for _, c := range policy {
			out[i] = append(out[i], swapEdge{assets[c.from], assets[c.to]})
		}
	}
	return out, nil
}

type catalogEdgePolicy struct {
	swaps []conversion
	leg   byte
}

func (p catalogEdgePolicy) conversion() conversion { return p.swaps[p.leg] }

func catalogSwap(from, to string) (catalogEdgePolicy, error) {
	for _, policy := range catalogSwaps {
		for index, c := range policy {
			if c == (conversion{from, to}) {
				return catalogEdgePolicy{swaps: policy, leg: byte(index)}, nil
			}
		}
	}
	return catalogEdgePolicy{}, fmt.Errorf("no catalog swap policy swaps %s into %s", from, to)
}

func swapsName(conversions []conversion) string {
	names := make([]string, len(conversions))
	for i, c := range conversions {
		names[i] = c.from + "->" + c.to
	}
	return strings.Join(names, "/")
}

type swapAsset struct {
	symbol                 string
	custody, mint, program solana.PublicKey
}

// programAccounts are the accounts a shared route may move a through on
// Jupiter's side: each program authority's token account of it, or the
// vault's own account for PYUSD. The swap API routes PYUSD through no
// program authority's token account: every V2 shared-accounts answer with
// PYUSD in or out (8 edges, testdata/jupiter-v2-swap-instructions.json) puts
// the vault's own PYUSD account in that slot, while USDG, with the same
// Token-2022 extensions, goes through the authority's. Jupiter still keeps the
// output in the destination (policy's TestSharedRouteV2PYUSDTamperOnMainnet).
func (a swapAsset) programAccounts() []solana.PublicKey {
	if a.mint == kaminoKey(pyusdMint) {
		return []solana.PublicKey{a.custody}
	}
	return jupiter.AuthorityTokenAccounts(jupiter.APIAuthorities, a.mint, a.program)
}

func asset(symbol, custody, mint, program string) swapAsset {
	return swapAsset{symbol: symbol, custody: kaminoKey(custody), mint: kaminoKey(mint), program: kaminoKey(program)}
}

func usdcAsset(v *Vault) swapAsset { return asset("USDC", v.cash, fleet.USDCMint, classicTokenProgram) }

func collateralAsset(r RuntimeRoute) swapAsset {
	return asset(r.CollateralSymbol, r.CollateralCustody, r.Kamino.CollateralMint, r.CollateralTokenProgram)
}

func debtAsset(r RuntimeRoute) swapAsset {
	return asset(r.DebtSymbol, r.DebtCustody, r.Kamino.DebtMint, r.DebtTokenProgram)
}

func routeSwapAssets(v *Vault) (map[string]swapAsset, error) {
	usdg, err := spl.AssociatedTokenAddress(kaminoKey(v.squads), kaminoKey(fleet.USDGMint), solana.Token2022ProgramID)
	if err != nil {
		return nil, err
	}
	out := map[string]swapAsset{"USDC": usdcAsset(v), "USDG": asset("USDG", usdg.String(), fleet.USDGMint, token2022Program)}
	for _, r := range v.routes {
		out[r.CollateralSymbol], out[r.DebtSymbol] = collateralAsset(r), debtAsset(r)
	}
	return out, nil
}

type swapEdge struct{ from, to swapAsset }

func (e swapEdge) conversion() conversion { return conversion{e.from.symbol, e.to.symbol} }

func (e swapEdge) allowed(v *Vault, data ...squads.DataConstraintView) squads.InstructionConstraintView {
	return vaultSwap(v, []swapAsset{e.from}, []swapAsset{e.to}, data...)
}

func swapPolicy(v *Vault, edges ...swapEdge) squads.Policy {
	constraints := make([]squads.InstructionConstraintView, len(edges))
	for i, edge := range edges {
		constraints[i] = edge.allowed(v)
	}
	return vaultPolicy(v, constraints...)
}

func pinned(addresses ...string) squads.Slot {
	keys := make([]solana.PublicKey, len(addresses))
	for i, address := range addresses {
		keys[i] = kaminoKey(address)
	}
	return squads.Pin(keys...)
}

func vaultCollateral(v *Vault, reserve, custody squads.Slot) kamino.CollateralAllowed {
	return kamino.OwnCollateralAllowed(kaminoKey(v.squads), reserve, custody)
}

func vaultDebt(v *Vault, market, custody squads.Slot) kamino.LiquidityAllowed {
	return kamino.OwnDebtAllowed(kaminoKey(v.squads), market, custody)
}

var hastraConversions = [policy.HastraLegs]conversion{policy.HastraStakeDeposit: {"wYLDS", "AUTO"}, policy.HastraStakeRedeem: {"AUTO", "wYLDS"},
	policy.HastraMintDeposit: {"USDC", "wYLDS"}}

func hastraName() string { return swapsName(hastraConversions[:]) }

func hastraPolicy(v *Vault) (squads.Policy, error) {
	out, _, _, err := policy.HastraConstraints(kaminoKey(v.squads))
	return vaultPolicy(v, out[:]...), err
}

func vaultSwap(v *Vault, from, to []swapAsset, data ...squads.DataConstraintView) squads.InstructionConstraintView {
	side := func(assets []swapAsset) (custody, programAccount, mint, program squads.Slot) {
		var custodies, programAccounts, mints, programs []solana.PublicKey
		for _, a := range assets {
			custodies, mints = append(custodies, a.custody), append(mints, a.mint)
			programAccounts = append(programAccounts, a.programAccounts()...)
			if !slices.Contains(programs, a.program) {
				programs = append(programs, a.program)
			}
		}
		return squads.Pin(custodies...), squads.Pin(programAccounts...), squads.Pin(mints...), squads.Pin(programs...)
	}
	source, programSource, sourceMint, sourceProgram := side(from)
	destination, programDestination, destinationMint, destinationProgram := side(to)
	return jupiter.SharedAccountsRouteV2Allowed(jupiter.SharedRouteV2Allowed{ProgramAuthority: squads.Pin(jupiter.Authorities(jupiter.APIAuthorities)...),
		User: squads.Pin(kaminoKey(v.squads)), Source: source, ProgramSource: programSource, ProgramDestination: programDestination,
		Destination: destination, SourceMint: sourceMint, DestinationMint: destinationMint, SourceTokenProgram: sourceProgram,
		DestinationTokenProgram: destinationProgram}, data...)
}

func obligationInitAllowed(route RuntimeRoute) (squads.InstructionConstraintView, error) {
	vault := kaminoKey(route.Kamino.Vault)
	metadata, err := kamino.UserMetadataAddress(vault)
	if err != nil {
		return squads.InstructionConstraintView{}, err
	}
	return kamino.InitObligationAllowed(kamino.ObligationInitAllowed{Owner: squads.Pin(vault), FeePayer: squads.Pin(vault),
		Obligation: pinned(route.Kamino.Obligation), LendingMarket: pinned(route.Kamino.Market), Seed1: pinned(route.Kamino.CollateralMint),
		Seed2: pinned(route.Kamino.DebtMint), OwnerUserMetadata: squads.Pin(metadata)}, 1, 0), nil
}

const (
	bridgeArmLeg = iota
	bridgeCapitalLeg
	bridgeCapitalLegs
)

const (
	bridgeStageLeg = iota
	bridgeStageLegs
)

// bridgePolicyKey is the policy v's bridge executes action through: a
// Trustful NAV report is a deposit of nothing, under the Deposit policy.
func bridgePolicyKey(v *Vault, action Action) policyKey {
	if v.trustful() && (action == ReportNAV || action == PayPerformanceFee) {
		action = VoltrAllocateToSquads
	}
	return policyKey{action: action}
}

func trustfulBridgePolicies(v *Vault) map[Action]squads.Policy {
	pin, free := squads.Pin, squads.Any
	vault, usdc, custody := solanaKey(v.squads), solanaKey(fleet.USDCMint), solanaKey(v.cash)
	accounts := voltr.StrategyAllowed{Manager: pin(vault), Protocol: free, Vault: pin(solanaKey(v.VoltrVault)), Strategy: pin(solanaKey(v.Strategy)),
		AdaptorAddReceipt: free, StrategyInitReceipt: free, VaultAssetIdleAuth: free, VaultStrategyAuth: free, AssetMint: pin(usdc),
		LPMint: free, VaultAssetIdleATA: free, VaultStrategyAssetATA: pin(solanaKey(v.strategyATA)), AssetTokenProgram: pin(solana.TokenProgramID),
		AdaptorProgram: pin(voltr.TrustfulProgramID)}
	data := func(discriminator [8]byte, minimum uint64) []squads.DataConstraintView {
		amount := []squads.DataConstraintView{squads.DataU64(voltr.StrategyAmountOffset, squads.OpLessThanOrEqualTo, strategyTwoBridgeLegCapRaw)}
		if minimum > 0 {
			amount = append(amount, squads.DataU64(voltr.StrategyAmountOffset, squads.OpGreaterThanOrEqualTo, minimum))
		}
		return append(amount, squads.DataBytes(voltr.StrategyAdaptorCallOffset, voltr.TrustfulCall(discriminator)),
			squads.DataU64(voltr.TrustfulEndValueOffset, squads.OpLessThanOrEqualTo, bridgeMaxNAV))
	}
	var deposit [trustfulDepositLegs]squads.InstructionConstraintView
	deposit[trustfulDepositLeg] = voltr.DepositStrategyAllowed(accounts, []squads.AccountSlot[squads.Slot]{squads.Writable(pin(custody))},
		data(voltr.TrustfulDepositDiscriminator, 0)...)
	var withdraw [trustfulWithdrawLegs]squads.InstructionConstraintView
	withdraw[trustfulHoldLeg] = spl.TransferCheckedAllowed(solana.TokenProgramID, spl.TransferAllowed{Source: pin(custody), Mint: pin(usdc),
		Destination: pin(solanaKey(v.holding)), Authority: pin(vault)}, 6,
		squads.DataU64(spl.TransferCheckedAmountOffset, squads.OpGreaterThan, 0), squads.DataU64(spl.TransferCheckedAmountOffset, squads.OpLessThanOrEqualTo, strategyTwoBridgeLegCapRaw))
	withdraw[trustfulWithdrawLeg] = voltr.WithdrawStrategyAllowed(accounts,
		[]squads.AccountSlot[squads.Slot]{squads.ReadOnly(pin(solanaKey(v.holdingAuth))), squads.Writable(pin(solanaKey(v.holding)))},
		data(voltr.TrustfulWithdrawDiscriminator, 1)...)
	return map[Action]squads.Policy{VoltrAllocateToSquads: bridgePolicy(v, deposit[:]...), StageSquadsToVoltr: bridgePolicy(v, withdraw[:]...)}
}

func bridgePolicy(v *Vault, legs ...squads.InstructionConstraintView) squads.Policy {
	out := vaultPolicy(v, legs...)
	out.SpendingLimits = []squads.SpendingLimitView{{Mint: solanaKey(fleet.USDCMint), Period: squads.PeriodDaily, MaxPerPeriod: bridgeDailyCapRaw}}
	return out
}

func bridgePolicies(v *Vault) map[Action]squads.Policy {
	if v.trustful() {
		return trustfulBridgePolicies(v)
	}
	pin, free := squads.Pin, squads.Any
	vault, settings, strategy, ticket := solanaKey(v.squads), solanaKey(backyardSettings), solanaKey(v.Strategy), solanaKey(reportTicketPDA)
	usdc, custody, strategyATA := solanaKey(fleet.USDCMint), solanaKey(v.cash), solanaKey(v.strategyATA)

	capital := func(offset uint64) []squads.DataConstraintView {
		return []squads.DataConstraintView{squads.DataU64(offset, squads.OpGreaterThan, 0), squads.DataU64(offset, squads.OpLessThanOrEqualTo, strategyTwoBridgeLegCapRaw)}
	}
	nothing := func(offset uint64) []squads.DataConstraintView {
		return []squads.DataConstraintView{squads.DataU64(offset, squads.OpEquals, 0)}
	}
	reportArgs := anchor.OptionSomeHeader(bridgeReportLen)
	reportArgs = append(reportArgs, bridgeReportVersion)
	arm := func(operation byte, amount func(uint64) []squads.DataConstraintView) squads.InstructionConstraintView {
		data := append(amount(armAmountOffset),
			squads.DataU64(armReportArgsOffset+bridgeReportArgsPrefixLen+bridgeReportNAVOffset, squads.OpLessThanOrEqualTo, bridgeMaxNAV),
			squads.DataBytes(armReportArgsOffset, reportArgs))
		return armReportAllowed(v, armReport[squads.Slot]{Strategy: pin(strategy), Ticket: pin(ticket), Settings: free, Vault: free}, operation, data...)
	}
	move := func(allowed func(voltr.StrategyAllowed, []squads.AccountSlot[squads.Slot], ...squads.DataConstraintView) squads.InstructionConstraintView,
		adaptorInstruction []byte, amount func(uint64) []squads.DataConstraintView) squads.InstructionConstraintView {
		call := anchor.OptionSome(adaptorInstruction)
		reportOffset := uint64(voltr.StrategyAdaptorCallOffset + len(call) + bridgeReportArgsPrefixLen)
		data := append(amount(voltr.StrategyAmountOffset),
			squads.DataU64(reportOffset+bridgeReportNAVOffset, squads.OpLessThanOrEqualTo, bridgeMaxNAV),
			squads.DataBytes(voltr.StrategyAdaptorCallOffset, append(call, reportArgs...)))
		accounts := voltr.StrategyAllowed{Manager: pin(vault), Protocol: free, Vault: pin(solanaKey(v.VoltrVault)), Strategy: pin(strategy),
			AdaptorAddReceipt: free, StrategyInitReceipt: free, VaultAssetIdleAuth: free, VaultStrategyAuth: free, AssetMint: pin(usdc),
			LPMint: free, VaultAssetIdleATA: free, VaultStrategyAssetATA: pin(strategyATA), AssetTokenProgram: pin(solana.TokenProgramID),
			AdaptorProgram: pin(solanaKey(v.Adaptor))}
		remaining := bridgeRemainingSlots(bridgeRemaining[squads.Slot]{Settings: pin(settings), Vault: pin(vault), Custody: pin(custody), Ticket: pin(ticket)})
		return allowed(accounts, remaining, data...)
	}
	twoLegs := func(armLeg, capitalLeg squads.InstructionConstraintView) squads.Policy {
		var legs [bridgeCapitalLegs]squads.InstructionConstraintView
		legs[bridgeArmLeg], legs[bridgeCapitalLeg] = armLeg, capitalLeg
		return bridgePolicy(v, legs[:]...)
	}
	var stage [bridgeStageLegs]squads.InstructionConstraintView
	stage[bridgeStageLeg] = spl.TransferCheckedAllowed(solana.TokenProgramID, spl.TransferAllowed{Source: pin(custody), Mint: pin(usdc),
		Destination: pin(strategyATA), Authority: pin(vault)}, 6, capital(spl.TransferCheckedAmountOffset)...)

	return map[Action]squads.Policy{
		VoltrAllocateToSquads: twoLegs(arm(reportTicketDeposit, capital), move(voltr.DepositStrategyAllowed, adaptorDepositDiscriminator, capital)),
		ReportNAV:             twoLegs(arm(reportTicketDeposit, nothing), move(voltr.DepositStrategyAllowed, adaptorDepositDiscriminator, nothing)),
		VoltrRestoreIdle:      twoLegs(arm(reportTicketWithdraw, capital), move(voltr.WithdrawStrategyAllowed, adaptorWithdrawDiscriminator, capital)),
		StageSquadsToVoltr:    bridgePolicy(v, stage[:]...),
	}
}
