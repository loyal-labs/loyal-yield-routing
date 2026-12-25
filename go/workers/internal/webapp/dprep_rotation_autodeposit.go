package webapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// autodepositUpdate moves the policy behind the wallet's current Autodeposit to
// the current router key with its rules unchanged. The recurring delegation, the
// token approval and the Autodeposit record name the policy account or no policy
// at all, so the limit, the wallet floor and the on or paused choice all stay.
type autodepositUpdate struct {
	policy       solana.PublicKey
	instruction  squads.Instruction
	packetLength int
	cost         rotationCost
}

func isAutodepositPolicy(account *chain.Account) bool {
	decoded, err := squads.DecodeProgramInteractionPolicy(account)
	if err != nil || len(decoded.Constraints) == 0 {
		return false
	}
	for _, constraint := range decoded.Constraints {
		if constraint.ProgramID != autodepositSubscriptionsProgram {
			return false
		}
	}
	return true
}

// buildAutodepositUpdate rebuilds the installed policy for policySigner. It
// refuses a policy with anything the rebuilt one would not carry over.
func buildAutodepositUpdate(account EarnAccount, policySigner solana.PublicKey, installed *chain.Account) (*autodepositUpdate, error) {
	decoded, err := squads.DecodeProgramInteractionPolicy(installed)
	if err != nil {
		return nil, err
	}
	if decoded.Threshold != 1 || decoded.TimeLock != 0 || len(decoded.Signers) != 1 || decoded.Permissions[0] != squads.FullPermissions ||
		decoded.Full == nil || decoded.Full.PreHook || decoded.Full.PostHook || decoded.Full.HasExpiration || len(decoded.Full.Payload.SpendingLimits) > 0 {
		return nil, errors.New("Autodeposit policy has terms an update would drop")
	}
	ix, err := squads.PolicyUpdate(account.Settings, account.Wallet, installed.Key, policySigner, earnprep.EarnVaultIndex, decoded.Constraints)
	if err != nil {
		return nil, err
	}
	length, err := depositPacketLength(account.Wallet, ix)
	if err != nil {
		return nil, err
	}
	if depositPacketOverLimit(length) {
		return nil, fmt.Errorf("Autodeposit policy update takes %d bytes", length)
	}
	return &autodepositUpdate{policy: installed.Key, instruction: ix, packetLength: length, cost: rotationCost{
		policySpace:    policySpace(len(ix.Data)+policySpaceOverUpdate, decoded.Constraints),
		policyLamports: installed.Lamports,
	}}, nil
}

// rotationAutodeposit returns nil when no retired policy carries the wallet's
// current Autodeposit. Retired Autodeposit policies the record does not name are
// leftovers of earlier setups and are removed like any other. It refuses rather
// than let the rotation drop an Autodeposit the owner still has.
func (h earnRoutes) rotationAutodeposit(ctx context.Context, account EarnAccount, state earnPolicyRotationState) (*autodepositUpdate, error) {
	if !slices.ContainsFunc(state.retired, func(entry retiredPolicyAccount) bool { return entry.autodeposit }) {
		return nil, nil
	}
	current, err := h.currentAutodepositPolicy(ctx, account)
	if err != nil {
		slog.Warn("earn policy rotation cannot read Autodeposit", "settings", account.Settings.String(), "error", err)
		return nil, earnError(http.StatusServiceUnavailable, "autodeposit_state_unavailable",
			"We couldn't check your Autodeposit settings, so nothing was changed. Try again in a minute.")
	}
	return carryAutodeposit(account, h.PolicySigner, state, current)
}

func carryAutodeposit(account EarnAccount, policySigner solana.PublicKey, state earnPolicyRotationState, current string) (*autodepositUpdate, error) {
	for _, entry := range state.retired {
		if !entry.autodeposit || entry.address.String() != current {
			continue
		}
		index := slices.IndexFunc(state.accounts, func(installed *chain.Account) bool { return installed != nil && installed.Key == entry.address })
		update, err := buildAutodepositUpdate(account, policySigner, state.accounts[index])
		if err != nil {
			slog.Error("earn policy rotation cannot keep Autodeposit", "policy", current, "error", err)
			return nil, earnError(http.StatusConflict, "autodeposit_not_portable",
				"This security update can't keep your Autodeposit. Delete Autodeposit in Earn, run the update, then set it up again. Nothing was changed.")
		}
		return update, nil
	}
	return nil, nil
}

func (h earnRoutes) currentAutodepositPolicy(ctx context.Context, account EarnAccount) (string, error) {
	if h.YieldDB == nil {
		return "", errors.New("yield database is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var policy string
	err := h.YieldDB.QueryRow(ctx, `SELECT policy_account
FROM loyal_yield.balance_sweep_targets
WHERE wallet = $1 AND settings = $2 AND vault_index = $3 AND chain_status <> 'closed'
ORDER BY last_seen_slot DESC
LIMIT 1`, account.Wallet.String(), account.Settings.String(), int16(earnprep.EarnVaultIndex)).Scan(&policy)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read current Autodeposit policy: %w", err)
	}
	return policy, nil
}
