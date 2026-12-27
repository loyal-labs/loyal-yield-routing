package webapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// idleVault is the money in the Earn vault's own token accounts, in no Kamino
// reserve. A pull through a retired router key leaves USDC there for owners who
// had already left Earn, so no position row and no policy says it exists.
type idleVault []stateVaultIdleRow

func (h earnRoutes) idleVault(ctx context.Context, account EarnAccount) (idleVault, error) {
	if h.Chain == nil {
		return nil, errors.New("Solana RPC client is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	holdings, err := earnprep.FetchIdleHoldings(ctx, h.Chain, string(account.Cluster), account.Vault)
	if err != nil {
		return nil, err
	}
	var idle idleVault
	for _, holding := range holdings {
		// A full exit may leave this much behind; it is not a balance.
		if holding.AmountRaw < finalExitIdleDustToleranceRaw || holding.AmountRaw > math.MaxInt64 {
			continue
		}
		slot, err := strconv.ParseInt(holding.Provenance["sourceSlot"], 10, 64)
		if err != nil {
			return nil, err
		}
		idle = append(idle, stateVaultIdleRow{
			Mint: holding.LiquidityMint.String(), AmountRaw: int64(holding.AmountRaw), Owner: account.Vault.String(),
			TokenAccount: holding.Provenance["tokenAccount"], SourceCommitment: string(rpc.CommitmentConfirmed),
			ObservedSlot: slot, ObservedAt: time.Now().UTC(),
		})
	}
	return idle, nil
}

// idleVaultOrNone is for reads that must still answer when the chain does not.
func (h earnRoutes) idleVaultOrNone(ctx context.Context, account EarnAccount) idleVault {
	idle, err := h.idleVault(ctx, account)
	if err != nil {
		slog.Warn("earn idle vault read failed", "settings", account.Settings.String(), "error", err)
	}
	return idle
}

// position is what an owner without a recorded position sees. It is only for
// responses: it has no row, so nothing may write or reconcile it.
func (v idleVault) position(account EarnAccount) *stateYieldPositionRow {
	if len(v) == 0 {
		return nil
	}
	main, total := v[0], int64(0)
	for _, row := range v {
		if row.AmountRaw > main.AmountRaw {
			main = row
		}
		total += row.AmountRaw
	}
	return &stateYieldPositionRow{
		Settings: account.Settings.String(), VaultIndex: int16(earnprep.EarnVaultIndex), VaultPubkey: account.Vault.String(),
		InitialReserve: main.TokenAccount, InitialLiquidityMint: main.Mint, PrincipalAmountRaw: total,
		CurrentReserve: main.TokenAccount, CurrentLiquidityMint: main.Mint, CurrentAmountRaw: total,
		CurrentObservedSlot: main.ObservedSlot, CurrentObservedAt: main.ObservedAt, Status: "active",
	}
}

// EarnIdleReturn offers to send the vault's idle USDC to the wallet as the last
// step of the security update.
type EarnIdleReturn struct {
	AmountRaw string `json:"amountRaw"`
	Default   bool   `json:"default" doc:"What happens when the client does not choose: true returns it, false keeps it in Earn"`
}

// returnOffer is nil while Autodeposit is on, because it would pull the money
// straight back. An owner with a position keeps the money in Earn unless they
// choose otherwise; an owner without one never asked for it to be there.
func (v idleVault) returnOffer(account EarnAccount, hasPosition, autodepositOn bool) *EarnIdleReturn {
	if row := v.usdc(account); row != nil && !autodepositOn {
		return &EarnIdleReturn{AmountRaw: strconvFormatInt(row.AmountRaw), Default: !hasPosition}
	}
	return nil
}

func (v idleVault) usdc(account EarnAccount) *stateVaultIdleRow {
	mint := earnUSDCMint(account.Cluster).String()
	for i := range v {
		if v[i].Mint == mint {
			return &v[i]
		}
	}
	return nil
}

const (
	idleUSDCReturn = "return"
	idleUSDCKeep   = "keep"
)

// rotationIdleReturn builds the transfer that ends a security update, or nil
// when the money stays in Earn. Only an owner who asked for the money is
// refused when it cannot be checked; for the rest the update matters more.
func (h earnRoutes) rotationIdleReturn(ctx context.Context, account EarnAccount, choice string) (*EarnPolicyRotateTransaction, error) {
	if choice == idleUSDCKeep {
		return nil, nil
	}
	tx, err := h.idleReturnTransaction(ctx, account, choice == idleUSDCReturn)
	if err == nil {
		return tx, nil
	}
	slog.Warn("earn policy rotation cannot return idle USDC", "settings", account.Settings.String(), "error", err)
	if choice == idleUSDCReturn {
		return nil, earnError(http.StatusServiceUnavailable, "idle_return_unavailable",
			"We couldn't check the USDC in your Earn vault, so nothing was changed. Try again in a minute.")
	}
	return nil, nil
}

func (h earnRoutes) idleReturnTransaction(ctx context.Context, account EarnAccount, asked bool) (*EarnPolicyRotateTransaction, error) {
	hasPosition, autodepositOn, err := h.idleReturnFacts(ctx, account)
	if err != nil {
		return nil, err
	}
	idle, err := h.idleVault(ctx, account)
	if err != nil {
		return nil, err
	}
	offer := idle.returnOffer(account, hasPosition, autodepositOn)
	if offer == nil || !(asked || offer.Default) {
		return nil, nil
	}
	return h.buildIdleReturn(ctx, account, uint64(idle.usdc(account).AmountRaw))
}

func (h earnRoutes) idleReturnFacts(ctx context.Context, account EarnAccount) (hasPosition, autodepositOn bool, err error) {
	if h.YieldDB == nil {
		return false, false, errors.New("yield database is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := h.YieldDB.QueryRow(ctx, `SELECT
  EXISTS (SELECT 1 FROM loyal_yield.user_yield_positions
    WHERE wallet_address = $1 AND settings = $2 AND vault_index = $3 AND status = 'active'),
  EXISTS (SELECT 1 FROM loyal_yield.balance_sweep_targets
    WHERE wallet = $1 AND settings = $2 AND vault_index = $3 AND desired_active AND chain_status = 'active')`,
		account.Wallet.String(), account.Settings.String(), int16(earnprep.EarnVaultIndex)).Scan(&hasPosition, &autodepositOn); err != nil {
		return false, false, fmt.Errorf("read Earn position and Autodeposit: %w", err)
	}
	return hasPosition, autodepositOn, nil
}

func (h earnRoutes) buildIdleReturn(ctx context.Context, account EarnAccount, amountRaw uint64) (*EarnPolicyRotateTransaction, error) {
	mint := earnUSDCMint(account.Cluster)
	instructions, err := idleTransfer(account, mint, solana.TokenProgramID, amountRaw)
	if err != nil {
		return nil, err
	}
	length, err := depositPacketLength(account.Wallet, instructions...)
	if err != nil {
		return nil, err
	}
	walletATA, err := spl.AssociatedTokenAddress(account.Wallet, mint, solana.TokenProgramID)
	if err != nil {
		return nil, err
	}
	held, err := dprepRoutes{earnRoutes: h}.lamportsAt(ctx, walletATA)
	if err != nil {
		return nil, err
	}
	return &EarnPolicyRotateTransaction{
		Operation:             wprepWireOperation(account.Wallet, instructions, nil),
		SerializedBytes:       length,
		RemovedPolicyAccounts: []string{},
		Stage:                 "return_idle",
		cost:                  rotationCost{accountSpace: tokenAccountDataLen, accountLamports: held},
	}, nil
}

// idleTransfer moves a token from the vault to the owner's wallet on the
// owner's signature alone: no policy and no Loyal key takes part.
func idleTransfer(account EarnAccount, mint, tokenProgram solana.PublicKey, amountRaw uint64) ([]squads.Instruction, error) {
	vaultATA, err := spl.AssociatedTokenAddress(account.Vault, mint, tokenProgram)
	if err != nil {
		return nil, err
	}
	walletATA, err := spl.AssociatedTokenAddress(account.Wallet, mint, tokenProgram)
	if err != nil {
		return nil, err
	}
	execute, err := wprepInput{Account: account}.memberSync([]squads.Instruction{
		wprepVaultTransfer(tokenProgram, vaultATA, mint, walletATA, account.Vault, amountRaw)})
	if err != nil {
		return nil, err
	}
	return []squads.Instruction{wprepIx(spl.CreateIdempotentATA(account.Wallet, account.Wallet, mint, tokenProgram)), execute}, nil
}
