package earnreconcile

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/big"
	"sort"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earncatalog"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/watch"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/anchor"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
)

var (
	kaminoDepositV1Discriminator  = anchor.Instruction("deposit_reserve_liquidity_and_obligation_collateral")
	kaminoWithdrawV1Discriminator = anchor.Instruction("withdraw_obligation_collateral_and_redeem_reserve_collateral")

	loyalHubProgram      = solana.MustPublicKeyFromBase58("LHUB3MMwYEwXqbfMdr1AQ8vkrJoubH37qoBxiy38smH")
	subscriptionsProgram = solana.MustPublicKeyFromBase58(earncatalog.SubscriptionsProgram)
	memoProgramV2        = solana.MustPublicKeyFromBase58("MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr")
	memoProgramV1        = solana.MustPublicKeyFromBase58("Memo1UhkJRfHyvLMcVucJwxXeuD728EqVDDwQDxFMNo")
	lighthouseProgram    = solana.MustPublicKeyFromBase58("L2TExMFKdjpN9kozasaurPirfHy9P8sbXoAN1qA3S95")
)

var allowedTopLevelPrograms = map[solana.PublicKey]bool{
	solana.ComputeBudget:                      true,
	solana.SystemProgramID:                    true,
	solana.TokenProgramID:                     true,
	solana.Token2022ProgramID:                 true,
	solana.SPLAssociatedTokenAccountProgramID: true,
	squads.ProgramID:                          true,
	kamino.ProgramID:                          true,
	kamino.FarmsProgramID:                     true,
	memoProgramV2:                             true,
	memoProgramV1:                             true,
	lighthouseProgram:                         true,
}

type kaminoFlowIx struct {
	isDeposit     bool
	obligation    solana.PublicKey
	market        solana.PublicKey
	reserve       solana.PublicKey
	liquidityMint solana.PublicKey
	amountArg     uint64
	hasAmountArg  bool
}

// ClassifyExecution inspects one finalized transaction touching vaultKey and
// decides whether it represents an unambiguous user Earn deposit or withdrawal,
// a non-cash-flow transaction (nil, nil), or an ambiguous cash-flow transaction
// requiring manual review.
func ClassifyExecution(
	signature string,
	exec *chain.Execution,
	vaultKey, walletKey solana.PublicKey,
	stables []watch.Stablecoin,
	fallbackReserve string,
	fallbackMarket *string,
) (*ChainFlow, *AmbiguousTx) {
	if exec == nil || exec.Err != nil || exec.Transaction == nil {
		return nil, nil
	}

	walletDeltas, walletOverflow := ownerStableDeltas(exec, walletKey, stables)
	if walletOverflow {
		return nil, &AmbiguousTx{
			Signature: signature,
			Slot:      exec.Slot,
			Reason:    "wallet_delta_overflow",
			Programs:  topLevelProgramStrings(exec),
		}
	}
	if len(walletDeltas) == 0 {
		return nil, nil
	}

	if exec.BlockTime == nil {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "missing_block_time",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     topLevelProgramStrings(exec),
		}
	}

	vaultDeltas, _ := ownerStableDeltas(exec, vaultKey, stables)
	topPrograms := topLevelProgramSet(exec)
	allPrograms := allProgramSet(exec)
	progsList := sortedProgramStrings(allPrograms)

	if len(walletDeltas) > 1 {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "multi_mint_wallet_delta",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}

	var flowMint solana.PublicKey
	var walletDelta int64
	for mint, delta := range walletDeltas {
		flowMint = mint
		walletDelta = delta
	}

	if allPrograms[subscriptionsProgram] {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "autodeposit_subscription_pull",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}

	if allPrograms[jupiter.ProgramID] || allPrograms[loyalHubProgram] {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "swap_in_tx",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}

	if !isSigner(exec, walletKey) {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "wallet_not_signer",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}

	for program := range topPrograms {
		if !allowedTopLevelPrograms[program] {
			return nil, &AmbiguousTx{
				Signature:    signature,
				Slot:         exec.Slot,
				Reason:       "unexpected_top_level_program",
				WalletDeltas: formatDeltaMap(walletDeltas),
				Programs:     progsList,
			}
		}
	}

	kaminoIxs := extractKaminoVaultFlows(exec, vaultKey)
	var deposits, withdraws []kaminoFlowIx
	for _, ix := range kaminoIxs {
		if ix.isDeposit {
			deposits = append(deposits, ix)
		} else {
			withdraws = append(withdraws, ix)
		}
	}

	confirmedAt := exec.BlockTime.UTC().Truncate(time.Millisecond)

	if walletDelta > 0 {
		// Wallet received stablecoin: Earn withdrawal.
		if len(deposits) > 0 {
			return nil, &AmbiguousTx{
				Signature:    signature,
				Slot:         exec.Slot,
				Reason:       "withdrawal_contains_kamino_deposit",
				WalletDeltas: formatDeltaMap(walletDeltas),
				Programs:     progsList,
			}
		}
		if len(withdraws) > 0 {
			first := withdraws[0]
			for _, ix := range withdraws[1:] {
				if ix.reserve != first.reserve || ix.market != first.market || ix.liquidityMint != first.liquidityMint {
					return nil, &AmbiguousTx{
						Signature:    signature,
						Slot:         exec.Slot,
						Reason:       "multi_reserve_withdrawal",
						WalletDeltas: formatDeltaMap(walletDeltas),
						Programs:     progsList,
					}
				}
			}
			if first.liquidityMint != flowMint {
				return nil, &AmbiguousTx{
					Signature:    signature,
					Slot:         exec.Slot,
					Reason:       "withdrawal_mint_mismatch",
					WalletDeltas: formatDeltaMap(walletDeltas),
					Programs:     progsList,
				}
			}
			mode := "partial"
			for _, ix := range withdraws {
				if ix.hasAmountArg && ix.amountArg == math.MaxUint64 {
					mode = "full"
					break
				}
			}
			market := first.market.String()
			return &ChainFlow{
				Kind:          FlowWithdrawal,
				Source:        "kamino",
				Signature:     signature,
				Slot:          exec.Slot,
				ConfirmedAt:   confirmedAt,
				TargetReserve: first.reserve.String(),
				Market:        &market,
				LiquidityMint: flowMint.String(),
				AmountRaw:     walletDelta,
				Mode:          mode,
			}, nil
		}

		// No Kamino instructions: check for a clean idle vault-to-wallet withdrawal via Squads.
		if allPrograms[squads.ProgramID] && vaultDeltas[flowMint] == -walletDelta {
			if fallbackReserve == "" {
				return nil, &AmbiguousTx{
					Signature:    signature,
					Slot:         exec.Slot,
					Reason:       "idle_withdrawal_missing_reserve",
					WalletDeltas: formatDeltaMap(walletDeltas),
					Programs:     progsList,
				}
			}
			mode := "partial"
			if postVaultBalance(exec, vaultKey, flowMint) == 0 {
				mode = "full"
			}
			return &ChainFlow{
				Kind:          FlowWithdrawal,
				Source:        "idle",
				Signature:     signature,
				Slot:          exec.Slot,
				ConfirmedAt:   confirmedAt,
				TargetReserve: fallbackReserve,
				Market:        cloneStringPtr(fallbackMarket),
				LiquidityMint: flowMint.String(),
				AmountRaw:     walletDelta,
				Mode:          mode,
			}, nil
		}

		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "unclassified_withdrawal",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}

	// walletDelta < 0: Wallet sent stablecoin (Earn deposit).
	if walletDelta == math.MinInt64 {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "wallet_delta_overflow",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}
	depositAmount := -walletDelta

	if len(withdraws) > 0 {
		return nil, &AmbiguousTx{
			Signature:    signature,
			Slot:         exec.Slot,
			Reason:       "deposit_contains_kamino_withdrawal",
			WalletDeltas: formatDeltaMap(walletDeltas),
			Programs:     progsList,
		}
	}
	if len(deposits) > 0 {
		first := deposits[0]
		for _, ix := range deposits[1:] {
			if ix.reserve != first.reserve || ix.market != first.market || ix.liquidityMint != first.liquidityMint {
				return nil, &AmbiguousTx{
					Signature:    signature,
					Slot:         exec.Slot,
					Reason:       "multi_reserve_deposit",
					WalletDeltas: formatDeltaMap(walletDeltas),
					Programs:     progsList,
				}
			}
		}
		if first.liquidityMint != flowMint {
			return nil, &AmbiguousTx{
				Signature:    signature,
				Slot:         exec.Slot,
				Reason:       "deposit_mint_mismatch",
				WalletDeltas: formatDeltaMap(walletDeltas),
				Programs:     progsList,
			}
		}
		market := first.market.String()
		return &ChainFlow{
			Kind:          FlowDeposit,
			Source:        "kamino",
			Signature:     signature,
			Slot:          exec.Slot,
			ConfirmedAt:   confirmedAt,
			TargetReserve: first.reserve.String(),
			Market:        &market,
			LiquidityMint: flowMint.String(),
			AmountRaw:     depositAmount,
		}, nil
	}

	return nil, &AmbiguousTx{
		Signature:    signature,
		Slot:         exec.Slot,
		Reason:       "unclassified_deposit",
		WalletDeltas: formatDeltaMap(walletDeltas),
		Programs:     progsList,
	}
}

func ownerStableDeltas(exec *chain.Execution, owner solana.PublicKey, stables []watch.Stablecoin) (map[solana.PublicKey]int64, bool) {
	out := make(map[solana.PublicKey]int64)
	for _, stable := range stables {
		delta := ownerTokenDelta(exec, stable.Mint, owner)
		if delta.Sign() == 0 {
			continue
		}
		if !delta.IsInt64() {
			return nil, true
		}
		out[stable.Mint] = delta.Int64()
	}
	return out, false
}

// ownerTokenDelta mirrors observer/earn/resolve.go's ownerTokenDelta accounting,
// resolving closed/reopened accounts by preferring Post.Owner when present.
func ownerTokenDelta(exec *chain.Execution, mint, owner solana.PublicKey) *big.Int {
	delta := new(big.Int)
	for _, post := range exec.Post {
		if post.Mint == mint && post.Owner == owner {
			delta.Add(delta, new(big.Int).SetUint64(post.Amount))
		}
	}
	for account, pre := range exec.Pre {
		if pre.Mint != mint {
			continue
		}
		rowOwner := pre.Owner
		if post, ok := exec.Post[account]; ok && post.Mint == mint {
			rowOwner = post.Owner
		}
		if rowOwner == owner {
			delta.Sub(delta, new(big.Int).SetUint64(pre.Amount))
		}
	}
	return delta
}

func postVaultBalance(exec *chain.Execution, vault, mint solana.PublicKey) uint64 {
	var total uint64
	for _, post := range exec.Post {
		if post.Mint == mint && post.Owner == vault {
			total += post.Amount
		}
	}
	return total
}

func isSigner(exec *chain.Execution, key solana.PublicKey) bool {
	if exec.Transaction == nil {
		return false
	}
	numSigners := int(exec.Transaction.Message.Header.NumRequiredSignatures)
	if numSigners > len(exec.Keys) {
		numSigners = len(exec.Keys)
	}
	for i := 0; i < numSigners; i++ {
		if exec.Keys[i] == key {
			return true
		}
	}
	return false
}

func topLevelProgramSet(exec *chain.Execution) map[solana.PublicKey]bool {
	set := make(map[solana.PublicKey]bool)
	for _, ix := range exec.Transaction.Message.Instructions {
		if int(ix.ProgramIDIndex) < len(exec.Keys) {
			set[exec.Keys[ix.ProgramIDIndex]] = true
		}
	}
	return set
}

func allProgramSet(exec *chain.Execution) map[solana.PublicKey]bool {
	set := topLevelProgramSet(exec)
	for _, group := range exec.Inner {
		for _, ix := range group.Instructions {
			if int(ix.ProgramIDIndex) < len(exec.Keys) {
				set[exec.Keys[ix.ProgramIDIndex]] = true
			}
		}
	}
	return set
}

func topLevelProgramStrings(exec *chain.Execution) []string {
	return sortedProgramStrings(topLevelProgramSet(exec))
}

func sortedProgramStrings(set map[solana.PublicKey]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k.String())
	}
	sort.Strings(out)
	return out
}

func formatDeltaMap(deltas map[solana.PublicKey]int64) map[string]int64 {
	out := make(map[string]int64, len(deltas))
	for mint, amount := range deltas {
		out[mint.String()] = amount
	}
	return out
}

func extractKaminoVaultFlows(exec *chain.Execution, vaultKey solana.PublicKey) []kaminoFlowIx {
	var out []kaminoFlowIx
	inspect := func(programIndex uint16, accountIndexes []uint16, data []byte) {
		if int(programIndex) >= len(exec.Keys) || exec.Keys[programIndex] != kamino.ProgramID {
			return
		}
		if len(data) < 8 || len(accountIndexes) < 6 {
			return
		}
		isDeposit := bytes.HasPrefix(data, kamino.DepositV2Discriminator[:]) || bytes.HasPrefix(data, kaminoDepositV1Discriminator[:])
		isWithdraw := bytes.HasPrefix(data, kamino.WithdrawV2Discriminator[:]) || bytes.HasPrefix(data, kaminoWithdrawV1Discriminator[:])
		if !isDeposit && !isWithdraw {
			return
		}
		resolve := func(pos int) (solana.PublicKey, bool) {
			idx := int(accountIndexes[pos])
			if idx >= len(exec.Keys) {
				return solana.PublicKey{}, false
			}
			return exec.Keys[idx], true
		}
		owner, ok0 := resolve(0)
		obligation, ok1 := resolve(1)
		market, ok2 := resolve(2)
		reserve, ok4 := resolve(4)
		mint, ok5 := resolve(5)
		if !ok0 || !ok1 || !ok2 || !ok4 || !ok5 || owner != vaultKey {
			return
		}
		ix := kaminoFlowIx{
			isDeposit:     isDeposit,
			obligation:    obligation,
			market:        market,
			reserve:       reserve,
			liquidityMint: mint,
		}
		if len(data) >= 16 {
			ix.amountArg = binary.LittleEndian.Uint64(data[8:16])
			ix.hasAmountArg = true
		}
		out = append(out, ix)
	}

	for _, ix := range exec.Transaction.Message.Instructions {
		inspect(ix.ProgramIDIndex, ix.Accounts, ix.Data)
	}
	for _, group := range exec.Inner {
		for _, ix := range group.Instructions {
			inspect(ix.ProgramIDIndex, ix.Accounts, ix.Data)
		}
	}
	return out
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
