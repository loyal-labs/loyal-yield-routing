package backyard

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
)

func budgetReserveRefreshInstructions(v *Vault, lane string) ([]compiledInstruction, error) {
	if _, err := v.route(lane); err != nil {
		return nil, err
	}
	seen := map[publicKey]bool{}
	var instructions []compiledInstruction
	for _, id := range []string{lane, PrimeUSDCLaneID} {
		prefix := kaminoRefreshInstructionsForRoute(v, id)
		if len(prefix) != 3 {
			return nil, staleHold("price_refresh_binding_unavailable")
		}
		for _, instruction := range prefix[:2] {
			reserve := instruction.accounts[0].key
			if !seen[reserve] {
				seen[reserve] = true
				instructions = append(instructions, instruction)
			}
		}
	}
	return instructions, nil
}

func budgetReserveRefreshInstructionsForLanes(v *Vault, lanes []string) ([]compiledInstruction, error) {
	seen := map[publicKey]bool{}
	var instructions []compiledInstruction
	for _, lane := range lanes {
		laneInstructions, err := budgetReserveRefreshInstructions(v, lane)
		if err != nil {
			return nil, err
		}
		for _, instruction := range laneInstructions {
			reserve := instruction.accounts[0].key
			if !seen[reserve] {
				seen[reserve] = true
				instructions = append(instructions, instruction)
			}
		}
	}
	return instructions, nil
}

func simulateLanesReserveRefreshOptional(ctx context.Context, v *Vault, c *chain.Client, feePayer publicKey, lanes []string, addresses, optional []string, minimumSlot int64) (int64, []ConfirmedAccount, error) {
	instructions, err := budgetReserveRefreshInstructionsForLanes(v, lanes)
	if err != nil {
		return 0, nil, err
	}
	allowed := make(map[string]struct{}, len(optional))
	for _, address := range optional {
		allowed[address] = struct{}{}
	}
	return simulateBudgetRefreshInstructionsWithOptional(ctx, c, feePayer, instructions, addresses, allowed, minimumSlot)
}

func simulateBudgetRefreshInstructions(ctx context.Context, c *chain.Client, feePayer publicKey, instructions []compiledInstruction, addresses []string, minimumSlot int64) (int64, []ConfirmedAccount, error) {
	return simulateBudgetRefreshInstructionsWithOptional(ctx, c, feePayer, instructions, addresses, nil, minimumSlot)
}

func simulateBudgetRefreshInstructionsWithOptional(ctx context.Context, c *chain.Client, feePayer publicKey, instructions []compiledInstruction, addresses []string, optional map[string]struct{}, minimumSlot int64) (int64, []ConfirmedAccount, error) {
	if err := validateDelegateKey(feePayer); err != nil {
		return 0, nil, err
	}
	for _, instruction := range instructions {
		if instruction.program != publicKey(kamino.ProgramID) || !bytesEqual(instruction.data, kamino.RefreshReserveDiscriminator[:]) || len(instruction.accounts) != 6 {
			return 0, nil, staleHold("invalid_price_refresh_instruction")
		}
	}
	// The simulating node replaces the zero blockhash with its own recent one,
	// so the message never names a blockhash that node has not seen yet.
	var hash publicKey
	// The RPC only returns accounts named in the message, so every requested
	// capture address rides along as a read-only static key. The fee payer is
	// already a message key; capture adds no signer, no write permission, and
	// no new instruction.
	capture := make([]publicKey, 0, len(addresses))
	seenCapture := map[publicKey]bool{}
	for _, address := range addresses {
		key, err := decodeKey(address)
		if err != nil {
			return 0, nil, err
		}
		if key == feePayer || seenCapture[key] {
			continue
		}
		seenCapture[key] = true
		capture = append(capture, key)
	}
	message, err := compileV1Message(feePayer, hash, instructions, v1Budget{units: maxComputeUnits}, capture...)
	if err != nil {
		return 0, nil, err
	}
	if _, err = checkedUnsignedMessage(message); err != nil {
		return 0, nil, err
	}
	wire := simulationWire(message)
	keys, err := publicKeys(addresses)
	if err != nil {
		return 0, nil, err
	}
	minimum := uint64(minimumSlot)
	opts := rpc.SimulateTransactionOpts{Commitment: rpc.CommitmentConfirmed, MinContextSlot: &minimum, ReplaceRecentBlockhash: true, Accounts: &rpc.SimulateTransactionAccountsOpts{Encoding: solana.EncodingBase64, Addresses: keys}}
	simulated, err := c.Simulate(ctx, wire, opts)
	// Let a lagging RPC catch up without lowering the required account slot.
	for retry := 0; retry < 2 && errors.Is(err, chain.ErrBehind); retry++ {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(250 * time.Millisecond):
			simulated, err = c.Simulate(ctx, wire, opts)
		}
	}
	var failure *chain.SimulationError
	if errors.As(err, &failure) {
		transactionError, _ := json.Marshal(failure.Err)
		return 0, nil, &PreSendHold{Reason: holdStale, Details: map[string]string{"cause": "price_refresh_simulation_failed", "transactionError": string(transactionError)}}
	}
	if err != nil {
		return 0, nil, &PreSendHold{Reason: holdStale, cause: err, Details: map[string]string{"cause": "price_refresh_simulation_unavailable", "rpcError": chain.Scrub(err.Error())}}
	}
	accounts := make([]ConfirmedAccount, len(addresses))
	for i, a := range simulated.Accounts {
		if a == nil {
			if _, permitted := optional[addresses[i]]; permitted {
				accounts[i] = ConfirmedAccount{Address: addresses[i]}
				continue
			}
			return 0, nil, staleHold("price_refresh_capture_incomplete")
		}
		accounts[i] = confirmedAccount(addresses[i], a)
	}
	return int64(simulated.Slot), accounts, nil
}
