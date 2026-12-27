package earnprep

import (
	"context"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
)

// FetchIdleHoldings reads what sits in the Earn vault's own token accounts. It
// needs no policy, so it also answers for an owner whose Earn policies are
// closed. Empty accounts are left out.
func FetchIdleHoldings(ctx context.Context, rpc RPC, cluster string, vault solana.PublicKey) ([]WithdrawHolding, error) {
	assets := withdrawProductAssets(cluster)
	keys := make([]solana.PublicKey, len(assets))
	for i, asset := range assets {
		ata, err := spl.AssociatedTokenAddress(vault, asset.Mint, asset.TokenProgram)
		if err != nil {
			return nil, err
		}
		keys[i] = ata
	}
	read, err := readWithdrawAccountsInChunks(ctx, rpc, keys, 0)
	if err != nil {
		return nil, err
	}
	observedAt := withdrawObservedAt(nil)
	var holdings []WithdrawHolding
	for i, asset := range assets {
		amount, err := withdrawIdleTokenAmount(read.valueAt(i), asset, vault)
		if err != nil {
			return nil, err
		}
		if amount > 0 {
			holdings = append(holdings, withdrawIdleHolding(amount, asset, observedAt, read.MaxObservedSlot, read.MaxObservedSlot, vault, keys[i]))
		}
	}
	return holdings, nil
}
