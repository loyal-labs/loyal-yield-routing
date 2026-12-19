package backyard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/solana-foundation/solana-go/v2"
)

// KaminoTermRolloverReceipt is the finalized transaction and the obligation
// and debt reserve read at or after its slot.
type KaminoTermRolloverReceipt struct {
	MessageSHA256    string           `json:"messageSha256"`
	SignedWireSHA256 string           `json:"signedWireSha256"`
	FeeLamports      uint64           `json:"feeLamports"`
	PreBalances      []uint64         `json:"preBalances"`
	PostBalances     []uint64         `json:"postBalances"`
	AccountReadSlot  int64            `json:"accountReadSlot"`
	Obligation       ConfirmedAccount `json:"obligation"`
	DebtReserve      ConfirmedAccount `json:"debtReserve"`
}

// rolloverReceiptFault is a finalized rollover whose evidence will never match;
// retrying it would hold the vault's term debt past its payoff cutoff.
type rolloverReceiptFault struct{ error }

func validateRolloverEffectsShape(e ExpectedEffects) error {
	if e.Schema != "loyal-backyard-rwa-expected-effects/v1" || e.Kind != effectsKaminoTermRollover || !e.Conserved || len(e.Accounts) != 0 ||
		e.Rollover == nil || e.Initialization != nil || e.Deposit != nil || e.Repayment != nil || e.ReturnData != nil || e.Sale != nil ||
		e.PerformanceFee != nil || e.ExitLiabilityRaw != nil || e.ForeignCustodyRaw != nil {
		return fmt.Errorf("invalid term rollover effects")
	}
	return nil
}

func (m RouteManifest) validateRolloverEffects(e ExpectedEffects) error {
	if err := validateRolloverEffectsShape(e); err != nil {
		return err
	}
	_, err := m.compileKaminoTermRolloverMessage(*e.Rollover)
	return err
}

// reconcileKaminoTermRollover proves the effect from the transaction itself:
// the recorded message finalized without error, so KLend ran every write and
// its rollover post checks (lending_checks.rs: reserve liquidity, borrowed
// amounts and vault balance unchanged). The accounts, read later, must agree
// unless the debt is gone; a payoff after the renewal is not its effect.
func (m RouteManifest) reconcileKaminoTermRollover(e ExpectedEffects, receipt ConfirmedTransactionEvidence) (Reconciliation, []byte, error) {
	delegate, err := m.delegateKey()
	if err != nil {
		return Reconciliation{}, nil, err
	}
	delegateAddress := encodeBase58(delegate[:])
	if err := m.validateRolloverEffects(e); err != nil {
		return Reconciliation{}, nil, err
	}
	r, n := *e.Rollover, receipt.Rollover
	if !receipt.Finalized || receipt.Slot <= 0 || receipt.Signature == "" || n == nil || receipt.Initialization != nil ||
		!tokenBalancesUnchanged(receipt.PreTokenBalances, receipt.PostTokenBalances) || receipt.ReturnData != nil ||
		n.AccountReadSlot < receipt.Slot || n.FeeLamports == 0 || n.FeeLamports > r.MaximumFeeLamports || !validSHA256(n.SignedWireSHA256) {
		return Reconciliation{}, nil, fmt.Errorf("term rollover receipt is incomplete")
	}
	message, err := m.compileKaminoTermRolloverMessage(r)
	if err != nil || n.MessageSHA256 != sha256Bytes(message) {
		return Reconciliation{}, nil, fmt.Errorf("term rollover message differs")
	}
	keys, err := messageKeys(message)
	if err != nil || len(keys) == 0 || len(n.PreBalances) != len(keys) || len(n.PostBalances) != len(keys) {
		return Reconciliation{}, nil, fmt.Errorf("term rollover balances are incomplete")
	}
	for i := range keys {
		before, after := n.PreBalances[i], n.PostBalances[i]
		if i == 0 {
			if encodeBase58(keys[0][:]) != delegateAddress || before < after || before-after != n.FeeLamports {
				return Reconciliation{}, nil, fmt.Errorf("term rollover network fee differs")
			}
		} else if before != after {
			return Reconciliation{}, nil, fmt.Errorf("term rollover changed a native balance")
		}
	}
	route, err := m.route(r.RouteLane)
	if err != nil {
		return Reconciliation{}, nil, err
	}
	obligation, err := decodeKaminoObligation(n.Obligation, route.Kamino)
	if err != nil {
		return Reconciliation{}, nil, err
	}
	reserve, err := decodeKaminoReserve(n.DebtReserve, route.Kamino.DebtMint, route.Kamino)
	if err != nil {
		return Reconciliation{}, nil, err
	}
	owed := obligation.debtRaw > 0
	if owed {
		end, known := obligation.debtBorrow.DebtTermEnd(reserve.terms)
		if obligation.debtBorrow.Rollover.Enabled || r.Reason == termRenewReason && (!known || int64(end) <= r.PriorSlotEndUnix) {
			return Reconciliation{}, nil, fmt.Errorf("term rollover left the obligation unrenewed or consenting")
		}
	}
	evidence, err := json.Marshal(map[string]any{"schema": "loyal-backyard-rwa-reconciled-effects/v1", "kind": effectsKaminoTermRollover, "reason": r.Reason,
		"source": "finalized-transaction-native-balances-and-accounts", "signature": receipt.Signature, "slot": receipt.Slot, "debtOwedAtRead": owed, "native": n})
	if err != nil {
		return Reconciliation{}, nil, err
	}
	return Reconciliation{ConfirmedSlot: receipt.Slot, EffectsSHA256: sha256Bytes(evidence), Conserved: true}, evidence, nil
}

// observeFinalizedKaminoTermRollover returns a rolloverReceiptFault when the
// finalized transaction is not the recorded one; only RPC errors retry.
func (m RouteManifest) observeFinalizedKaminoTermRollover(ctx context.Context, rpc *chain.Client, r KaminoTermRolloverRequest, op PersistedOperation) (ConfirmedTransactionEvidence, error) {
	var out ConfirmedTransactionEvidence
	if rpc == nil {
		return out, fmt.Errorf("term rollover RPC unavailable")
	}
	fault := func(text string) (ConfirmedTransactionEvidence, error) {
		return out, rolloverReceiptFault{fmt.Errorf("%s", text)}
	}
	d := op.Decision
	if d.Action != KaminoTermRollover || d.StrategyKey != r.RouteLane || d.Reason != r.Reason || d.Validate() != nil {
		return fault("term rollover journal decision differs")
	}
	message, err := m.compileKaminoTermRolloverMessage(r)
	if err != nil {
		return fault("term rollover request no longer compiles")
	}
	wire := op.SignedWire
	signed, signature, err := splitSignedWire(wire)
	if err != nil || allZero(signature) || !bytes.Equal(signed, message) || sha256Bytes(wire) != op.SignedWireSHA256 || encodeBase58(signature) != op.TransactionSignature ||
		op.RecentBlockhash != r.RecentBlockhash || op.LastValidBlockHeight != r.LastValidBlockHeight {
		return fault("term rollover persisted wire differs")
	}
	receipt, err := finalizedReceipt(ctx, rpc, op.TransactionSignature)
	if err != nil {
		return out, err
	}
	if receipt.Slot == 0 || int64(receipt.Slot) != op.ConfirmedSlot || receipt.Err != nil {
		return fault("term rollover finalized receipt differs")
	}
	if !chainTokenBalancesUnchanged(receipt.Pre, receipt.Post) || !receipt.ReturnProgram.IsZero() || !bytes.Equal(receipt.Wire, wire) {
		return fault("term rollover finalized transaction differs")
	}
	route, _ := m.route(r.RouteLane)
	batch, err := finalizedAccounts(ctx, rpc, []string{route.Kamino.Obligation, route.Kamino.DebtReserve}, int64(receipt.Slot))
	if err != nil {
		return out, err
	}
	if len(batch.Accounts) != 2 {
		return out, fmt.Errorf("term rollover finalized accounts unavailable")
	}
	out = ConfirmedTransactionEvidence{Finalized: true, Signature: op.TransactionSignature, Slot: int64(receipt.Slot),
		Rollover: &KaminoTermRolloverReceipt{MessageSHA256: sha256Bytes(message), SignedWireSHA256: op.SignedWireSHA256, FeeLamports: receipt.Fee,
			PreBalances: receipt.PreLamports, PostBalances: receipt.PostLamports, AccountReadSlot: batch.Slot,
			Obligation: accountAt(batch.Accounts, route.Kamino.Obligation), DebtReserve: accountAt(batch.Accounts, route.Kamino.DebtReserve)}}
	return out, nil
}

// tokenBalancesUnchanged holds when no listed token account moved; the cluster
// lists read-only token accounts such as the reserve supply with equal sides.
func tokenBalancesUnchanged(pre, post []TransactionTokenBalance) bool {
	before, err := transactionBalancesByAddress(pre)
	if err != nil {
		return false
	}
	after, err := transactionBalancesByAddress(post)
	if err != nil || len(before) != len(after) {
		return false
	}
	for address, b := range before {
		if a, ok := after[address]; !ok || a.Raw != b.Raw {
			return false
		}
	}
	return true
}

func chainTokenBalancesUnchanged(pre, post map[solana.PublicKey]chain.TokenBalance) bool {
	before, err := transactionTokenBalances(pre)
	if err != nil {
		return false
	}
	after, err := transactionTokenBalances(post)
	return err == nil && tokenBalancesUnchanged(before, after)
}
