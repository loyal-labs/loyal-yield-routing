package webapp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const (
	// One action byte and the policy address.
	policyRemoveActionBytes = 33
	// The deployed Squads program sizes a policy account from the settings
	// instruction that writes it, plus room for an owner on every account
	// constraint. An update leaves more slack than a create.
	policySpaceOverCreate            = 115
	policySpaceOverUpdate            = 275
	policySpaceOverAccountConstraint = 4
	// The mobile app pays 20,300 lamports of priority fee on a transaction with
	// room for it, and wallets may add their own.
	rotationPriorityFeeAllowance = 25_000
	lamportsPerSol               = 1_000_000_000
)

// rotationCost is what a rotation transaction moves besides its fee: rent for
// the policy account it writes, less what that account already holds, and the
// rent of the policies it removes.
type rotationCost struct {
	policySpace, policyLamports, refundLamports uint64
}

func policySpace(bytes int, constraints []squads.InstructionConstraintView) uint64 {
	for _, constraint := range constraints {
		for _, account := range constraint.AccountConstraints {
			bytes += policySpaceOverAccountConstraint
			if account.Owner == nil {
				bytes += solana.PublicKeyLength
			}
		}
	}
	return uint64(bytes)
}

func (c rotationCost) rentDue(rent map[uint64]uint64) uint64 {
	if c.policySpace == 0 {
		return 0
	}
	return rent[c.policySpace] - min(rent[c.policySpace], c.policyLamports)
}

// rotationRequiredLamports is the smallest balance that carries the wallet
// through every transaction in order. Squads creates a policy before it
// removes one, so each step has to pay its rent before its own refund arrives.
// Paying the fee may not leave the wallet below its own rent-exempt minimum.
func rotationRequiredLamports(txs []EarnPolicyRotateTransaction, rent map[uint64]uint64) uint64 {
	const fee = dprepLamportsPerSignature + rotationPriorityFeeAllowance
	required := rent[0]
	for i := len(txs) - 1; i >= 0; i-- {
		spent := fee + txs[i].cost.rentDue(rent)
		required = max(fee+rent[0], spent+required-min(required, txs[i].cost.refundLamports))
	}
	return required
}

func (h earnRoutes) rotationRequirement(ctx context.Context, txs []EarnPolicyRotateTransaction) (uint64, error) {
	rent := map[uint64]uint64{0: 0}
	for _, tx := range txs {
		rent[tx.cost.policySpace] = 0
	}
	for space := range rent {
		lamports, err := h.Chain.RentExempt(ctx, space)
		if err != nil {
			return 0, err
		}
		rent[space] = lamports
	}
	return rotationRequiredLamports(txs, rent), nil
}

func (h earnRoutes) requireRotationSol(ctx context.Context, wallet solana.PublicKey, txs []EarnPolicyRotateTransaction) error {
	required, err := h.rotationRequirement(ctx, txs)
	if err != nil {
		return err
	}
	balance, err := dprepRoutes{earnRoutes: h}.lamportsAt(ctx, wallet)
	if err != nil {
		return err
	}
	if balance >= required {
		return nil
	}
	return earnError(http.StatusConflict, "insufficient_native_sol", fmt.Sprintf(
		"The Earn security update needs about %s SOL in your wallet for network fees and account rent. Add at least %s SOL and try again. Nothing was changed.",
		solRoundedUp(required), solRoundedUp(required-balance)))
}

// solRoundedUp never names less than is needed.
func solRoundedUp(lamports uint64) string {
	const step = lamportsPerSol / 10_000
	return fmt.Sprintf("%.4f", float64((lamports+step-1)/step)/10_000)
}
