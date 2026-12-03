package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleet"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/fleetexec"
	"github.com/mr-tron/base58"
	"github.com/solana-foundation/solana-go/v2"
)

const retailOperatorUsage = `usage: loyal-engine retail drain-reserve --settings <settings> --policy <policy> --source-reserve <reserve> --target-reserve <reserve> [flags]
  Zero-spend atomic delegated rebalance from a liquidity-constrained KLend reserve to a
  liquid same-mint KLend reserve as external liquidity opens. Simulates by default; --send
  signs via sealed credential RETAIL_DELEGATE_KEYPAIR and lands each chunk.
  Reads RPC URL from credential RETAIL_SOLANA_RPC_URL (or SOLANA_RPC_URL, or --rpc-url in dry-run).`

func runRetailOperator(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 || args[0] != "drain-reserve" {
		return errors.New(retailOperatorUsage)
	}
	return runRetailDrainReserve(ctx, args[1:], out)
}

func runRetailDrainReserve(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("retail drain-reserve", flag.ContinueOnError)
	flags.SetOutput(out)
	settingsFlag := flags.String("settings", "", "Squads Settings account")
	vaultIndex := flags.Uint("vault-index", 1, "smart account vault index")
	policyFlag := flags.String("policy", "", "Squads route policy account")
	setupPolicyFlag := flags.String("setup-policy", "", "optional Squads setup policy account (if target obligation is absent)")
	sourceReserveFlag := flags.String("source-reserve", "", "source KLend reserve to drain")
	targetReserveFlag := flags.String("target-reserve", "", "target KLend reserve to deposit into")
	targetAmountRaw := flags.Uint64("target-amount-raw", 0, "total raw liquidity to move (0 = drain full source position)")
	minChunkRaw := flags.Uint64("min-chunk-raw", 10_000_000, "minimum raw liquidity chunk per transaction")
	maxChunkRaw := flags.Uint64("max-chunk-raw", 0, "optional maximum raw liquidity chunk per transaction (0 = uncapped)")
	delegateFlag := flags.String("delegate", "", "delegated signer public key (optional when RETAIL_DELEGATE_KEYPAIR credential is set)")
	rpcURLFlag := flags.String("rpc-url", "", "Solana RPC URL (optional when RETAIL_SOLANA_RPC_URL or SOLANA_RPC_URL credential is set)")
	maxFeeLamports := flags.Uint64("max-fee-lamports", 1_000_000, "maximum fee per transaction in lamports")
	maxPriorityFee := flags.Uint64("max-priority-fee", 250_000, "maximum compute unit price in micro-lamports")
	poll := flags.Duration("poll", 0, "watch interval to retry while waiting for liquidity (0 = single pass)")
	maxTxs := flags.Int("max-txs", 20, "maximum number of transactions to send in one run")
	send := flags.Bool("send", false, "sign and send transactions instead of simulating only")
	var luts publicKeys
	flags.Var(&luts, "lut", "Address Lookup Table pubkey to compress the V0 transaction (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *vaultIndex > 255 {
		return errors.New("--vault-index must be at most 255")
	}
	if *minChunkRaw == 0 {
		return errors.New("--min-chunk-raw must be positive")
	}
	if *send && *minChunkRaw < 1_000_000 {
		return errors.New("--send requires --min-chunk-raw >= 1000000 ($1.00) to avoid wasting fees on dust")
	}
	if *maxTxs <= 0 {
		return errors.New("--max-txs must be positive")
	}
	if *poll < 0 {
		return errors.New("--poll must not be negative")
	}
	for _, pair := range []struct {
		name, value string
	}{
		{"--settings", *settingsFlag},
		{"--policy", *policyFlag},
		{"--source-reserve", *sourceReserveFlag},
		{"--target-reserve", *targetReserveFlag},
	} {
		if _, err := solana.PublicKeyFromBase58(pair.value); err != nil {
			return fmt.Errorf("%s: %w", pair.name, err)
		}
	}
	if *setupPolicyFlag != "" {
		if _, err := solana.PublicKeyFromBase58(*setupPolicyFlag); err != nil {
			return fmt.Errorf("--setup-policy: %w", err)
		}
	}

	var delegateKey ed25519.PrivateKey
	var signerPubkey string
	if *send {
		raw, err := engine.Credential("RETAIL_DELEGATE_KEYPAIR")
		if err != nil {
			return err
		}
		key, err := parseRetailKey(raw)
		if err != nil {
			return errors.New("invalid RETAIL_DELEGATE_KEYPAIR")
		}
		delegateKey = key
		signerPubkey = base58.Encode(key[32:])
		if *delegateFlag != "" && *delegateFlag != signerPubkey {
			return fmt.Errorf("--delegate %s does not match RETAIL_DELEGATE_KEYPAIR public key %s", *delegateFlag, signerPubkey)
		}
	} else {
		if *delegateFlag != "" {
			key, err := solana.PublicKeyFromBase58(*delegateFlag)
			if err != nil {
				return fmt.Errorf("--delegate: %w", err)
			}
			signerPubkey = key.String()
		} else if raw, err := engine.OptionalCredential("RETAIL_DELEGATE_KEYPAIR"); err == nil && raw != "" {
			key, err := parseRetailKey(raw)
			if err != nil {
				return errors.New("invalid RETAIL_DELEGATE_KEYPAIR")
			}
			signerPubkey = base58.Encode(key[32:])
		} else {
			return errors.New("dry-run requires --delegate or RETAIL_DELEGATE_KEYPAIR credential")
		}
	}

	rpcEndpoint, err := resolveDrainRPCEndpoint(*rpcURLFlag)
	if err != nil {
		return err
	}
	client, err := chain.New(rpcEndpoint, 30*time.Second)
	if err != nil {
		return err
	}

	lutAddrs := make([]string, 0, len(luts))
	for _, key := range luts {
		lutAddrs = append(lutAddrs, key.String())
	}

	type drainEvent struct {
		Timestamp    string                  `json:"timestamp"`
		Mode         string                  `json:"mode"`
		Attempt      int                     `json:"attempt"`
		Action       string                  `json:"action"`
		MovedRaw     uint64                  `json:"movedRaw"`
		TargetRaw    uint64                  `json:"targetRaw"`
		RemainingRaw uint64                  `json:"remainingTargetRaw"`
		TxSentCount  int                     `json:"txSentCount"`
		Signature    string                  `json:"signature,omitempty"`
		LandedSlot   uint64                  `json:"landedSlot,omitempty"`
		Error        string                  `json:"error,omitempty"`
		Preparation  *fleet.DrainPreparation `json:"preparation,omitempty"`
	}
	emit := func(ev drainEvent) {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
		if *send {
			ev.Mode = "send"
		} else {
			ev.Mode = "dry_run"
		}
		ev.TargetRaw = *targetAmountRaw
		line, _ := json.Marshal(ev)
		_, _ = fmt.Fprintln(out, string(line))
	}

	var movedRaw uint64
	txSent := 0
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var remaining uint64
		if *targetAmountRaw > 0 {
			if movedRaw >= *targetAmountRaw {
				emit(drainEvent{Attempt: attempt, Action: "target_reached", MovedRaw: movedRaw, TxSentCount: txSent})
				return nil
			}
			remaining = *targetAmountRaw - movedRaw
		}

		req := fleet.DrainReserveRequest{
			Settings:            *settingsFlag,
			VaultIndex:          uint8(*vaultIndex),
			PolicyAccount:       *policyFlag,
			SetupPolicyAccount:  *setupPolicyFlag,
			Signer:              signerPubkey,
			SourceReserve:       *sourceReserveFlag,
			TargetReserve:       *targetReserveFlag,
			RemainingTargetRaw:  remaining,
			MinChunkRaw:         *minChunkRaw,
			MaxChunkRaw:         *maxChunkRaw,
			LookupTableAddrs:    lutAddrs,
			MaxFeeLamports:      *maxFeeLamports,
			MaxPriorityMicroLam: *maxPriorityFee,
		}

		prep, err := fleet.PrepareDrainReserve(ctx, client, req)
		if err != nil {
			emit(drainEvent{Attempt: attempt, Action: "prepare_failed", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Error: err.Error(), Preparation: &prep})
			if *poll == 0 || !isTransientDrainError(err) {
				return err
			}
		} else {
			switch prep.Status {
			case fleet.DrainStatusEmpty:
				emit(drainEvent{Attempt: attempt, Action: "source_empty", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Preparation: &prep})
				return nil
			case fleet.DrainStatusWaitingLiquidity:
				emit(drainEvent{Attempt: attempt, Action: "waiting_liquidity", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Preparation: &prep})
				if *poll == 0 {
					return nil
				}
			case fleet.DrainStatusReady:
				if !*send {
					emit(drainEvent{Attempt: attempt, Action: "simulated_ready", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Preparation: &prep})
					return nil
				}
				if txSent >= *maxTxs {
					emit(drainEvent{Attempt: attempt, Action: "max_txs_reached", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Preparation: &prep})
					return nil
				}
				wire, signErr := (fleetexec.DelegateSigner{FeePayer: delegateKey}).SignPreparedRoute(prep.Transaction, prep.LastValidBlockHeight)
				if signErr != nil {
					emit(drainEvent{Attempt: attempt, Action: "sign_failed", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Error: signErr.Error(), Preparation: &prep})
					return signErr
				}
				txSent++
				outcome, landErr := chain.Land(ctx, client, chain.Attempt{
					Wire:                 wire.SignedTransaction,
					Signature:            wire.TransactionSignature,
					LastValidBlockHeight: uint64(wire.LastValidBlockHeight),
					Required:             chain.Confirmed,
				}, chain.LandResendEvery, func(context.Context) error { return nil })
				if landErr != nil {
					emit(drainEvent{Attempt: attempt, Action: "land_error", MovedRaw: movedRaw, RemainingRaw: remaining, TxSentCount: txSent, Signature: wire.TransactionSignature, Error: landErr.Error(), Preparation: &prep})
					return landErr
				}
				switch outcome.Kind {
				case chain.Landed:
					movedRaw += prep.Plan.DepositLiquidity
					nextRemaining := uint64(0)
					if *targetAmountRaw > 0 && movedRaw < *targetAmountRaw {
						nextRemaining = *targetAmountRaw - movedRaw
					}
					emit(drainEvent{
						Attempt:      attempt,
						Action:       "landed",
						MovedRaw:     movedRaw,
						RemainingRaw: nextRemaining,
						TxSentCount:  txSent,
						Signature:    wire.TransactionSignature,
						LandedSlot:   outcome.Slot,
						Preparation:  &prep,
					})
					if prep.Plan.FullDrain || (*targetAmountRaw > 0 && movedRaw >= *targetAmountRaw) || *poll == 0 {
						return nil
					}
					continue
				case chain.Failed:
					// Stop immediately on the first on-chain failure to prevent retry loops.
					emit(drainEvent{
						Attempt:      attempt,
						Action:       "failed_on_chain",
						MovedRaw:     movedRaw,
						RemainingRaw: remaining,
						TxSentCount:  txSent,
						Signature:    wire.TransactionSignature,
						LandedSlot:   outcome.Slot,
						Error:        outcome.Err,
						Preparation:  &prep,
					})
					return fmt.Errorf("drain transaction %s failed on-chain at slot %d: %s", wire.TransactionSignature, outcome.Slot, outcome.Err)
				case chain.Expired:
					emit(drainEvent{
						Attempt:      attempt,
						Action:       "expired",
						MovedRaw:     movedRaw,
						RemainingRaw: remaining,
						TxSentCount:  txSent,
						Signature:    wire.TransactionSignature,
						Preparation:  &prep,
					})
					if *poll == 0 {
						return fmt.Errorf("drain transaction %s expired before confirmation", wire.TransactionSignature)
					}
				}
			}
		}

		timer := time.NewTimer(*poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func resolveDrainRPCEndpoint(flagValue string) (string, error) {
	if trimmed := strings.TrimSpace(flagValue); trimmed != "" {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return "", errors.New("--rpc-url must be an absolute HTTP or HTTPS URL")
		}
		return trimmed, nil
	}
	for _, name := range []string{"RETAIL_SOLANA_RPC_URL", "SOLANA_RPC_URL"} {
		if value, err := engine.OptionalCredential(name); err == nil && value != "" {
			return value, nil
		}
	}
	return "", errors.New("RPC URL missing: set credential RETAIL_SOLANA_RPC_URL, SOLANA_RPC_URL, or pass --rpc-url")
}

func isTransientDrainError(err error) bool {
	if errors.Is(err, chain.ErrUnavailable) || errors.Is(err, chain.ErrRateLimited) || errors.Is(err, chain.ErrBehind) {
		return true
	}
	// Liquidity can vanish between the account read and exact simulation.
	text := err.Error()
	return strings.Contains(text, "6008") || strings.Contains(text, "InsufficientLiquidity")
}
