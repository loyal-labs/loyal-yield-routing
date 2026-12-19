package backyard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
)

func buildSimulatePersist(ctx context.Context, database *Database, rpc *chain.Client, manifest RouteManifest, operationID string, request any, effects ExpectedEffects, credentials Credentials) error {
	if database == nil || rpc == nil || operationID == "" {
		return fmt.Errorf("build runtime dependencies are required")
	}
	signer, err := credentials.signer()
	if err != nil {
		return err
	}
	if manifest.delegate == (publicKey{}) {
		manifest, err = manifest.withDelegate(credentials.delegate)
		if err != nil {
			return err
		}
	} else if manifest.delegate != credentials.delegate {
		return fmt.Errorf("manifest delegate does not match signing credentials")
	}
	if database.delegate == (publicKey{}) {
		database.delegate = credentials.delegate
	} else if database.delegate != credentials.delegate {
		return fmt.Errorf("database delegate does not match signing credentials")
	}
	encoded, err := jsonMarshalExpectedEffects(effects)
	if err != nil {
		return err
	}
	protected, scoped := request.(withdrawalCostRequest)
	message, blockhash, height, err := compileRequest(manifest, withdrawalUnderlyingRequest(request))
	if err != nil {
		return err
	}
	if scoped {
		if err := database.reserveWithdrawalCost(ctx, operationID, protected.cost, message); err != nil {
			return err
		}
		if err := protected.cost.revalidate(ctx, message); err != nil {
			if cleanup := database.releaseUnsignedWithdrawalCost(ctx, operationID); cleanup != nil {
				return fmt.Errorf("%w: unsigned withdrawal reservation cleanup: %v", err, cleanup)
			}
			return err
		}
		slot, err := protected.cost.view.slot(ctx)
		if err == nil {
			err = validateWithdrawalRequestNAV(manifest, withdrawalUnderlyingRequest(request), time.Now(), slot)
		}
		if err != nil {
			if cleanup := database.releaseUnsignedWithdrawalCost(ctx, operationID); cleanup != nil {
				return fmt.Errorf("%w: unsigned withdrawal reservation cleanup: %v", err, cleanup)
			}
			return err
		}
	}
	// Database admission can wait behind another worker. Recompile after it so
	// every private NAV/economic seal is checked at the signing boundary.
	finalMessage, finalHash, finalHeight, err := compileRequest(manifest, withdrawalUnderlyingRequest(request))
	if err != nil || sha256Bytes(finalMessage) != sha256Bytes(message) || finalHash != blockhash || finalHeight != height {
		if scoped {
			if cleanup := database.releaseUnsignedWithdrawalCost(ctx, operationID); cleanup != nil {
				return fmt.Errorf("unsigned withdrawal reservation cleanup: %w", cleanup)
			}
		}
		if err != nil {
			return err
		}
		return staleHold("prepared_request_changed_before_signing")
	}
	if scoped {
		slot, checkErr := protected.cost.view.slot(ctx)
		if checkErr == nil {
			checkErr = protected.cost.validateSigningCertificate(ctx, withdrawalUnderlyingRequest(request), finalMessage, time.Now(), slot)
		}
		if checkErr != nil {
			if cleanup := database.releaseUnsignedWithdrawalCost(ctx, operationID); cleanup != nil {
				return fmt.Errorf("%w: unsigned withdrawal reservation cleanup: %v", checkErr, cleanup)
			}
			return checkErr
		}
	}
	var feeSimulation SimulationResult
	if effects.PerformanceFee != nil {
		// Simulation goes to an external RPC. Expose a non-broadcastable wire
		// until the sole writer has persisted the actual signed payment.
		if err := validateFeeEffects(manifest.vault, effects); err != nil {
			return err
		}
		feeSimulation, err = simulateWire(ctx, rpc, simulationWire(message), false)
		if err != nil {
			return simulationRefused(err)
		}
		feeSimulation.MessageSHA256 = sha256Bytes(message)
		r, ok := withdrawalUnderlyingRequest(request).(BridgeBuildRequest)
		if !ok || r.fee == nil || r.fee.Entry != *effects.PerformanceFee || !r.net.valid(time.Now(), feeSimulation.Slot) {
			return staleHold("looping_fee_certificate_expired")
		}
	}
	signed, err := signMessage(signer, credentials.delegate, message, blockhash, height)
	if err != nil {
		return err
	}
	if scoped {
		if err := database.bindWithdrawalCostWire(ctx, operationID, signed, encoded); err != nil {
			return err
		}
	}
	if effects.PerformanceFee != nil {
		return database.PersistSigned(ctx, operationID, signed, feeSimulation, encoded)
	}
	start := time.Now()
	simulation, err := simulateSigned(ctx, rpc, signed.signedWire)
	logStage("build_simulate", start)
	if err != nil {
		if scoped {
			return fmt.Errorf("withdrawal_signed_wire_recovery_required: %v", err)
		}
		return simulationRefused(err)
	}
	return database.PersistSigned(ctx, operationID, signed, simulation, encoded)
}

func simulationRefused(err error) error {
	if errors.Is(err, errConfirmedObservationUnavailable) {
		return err
	}
	var failure *simulationFailure
	if errors.As(err, &failure) {
		switch confirmedFailureReason(failure.raw, failure.logs) {
		case squadsSpendingLimitReason:
			return &PreSendHold{Reason: holdSpendingLimit, Details: map[string]string{"simulation": err.Error()}, cause: err}
		case jupiterSlippageReason:
			return &PreSendHold{Reason: holdPriceLimit, Details: map[string]string{"simulation": err.Error()}, cause: err}
		}
	}
	return &PreSendHold{Reason: holdChainRefused, Details: map[string]string{"simulation": err.Error()}, cause: err}
}

type simulationFailure struct {
	raw  json.RawMessage
	logs []string
	text string
}

func (f *simulationFailure) Error() string { return f.text }

func advanceNonterminalWithManifest(ctx context.Context, manifest RouteManifest, database *Database, rpc *chain.Client, operation PersistedOperation) error {
	if database == nil || rpc == nil || !IsNonterminal(operation.Status) {
		return fmt.Errorf("invalid nonterminal recovery input")
	}
	switch operation.Status {
	case Decided, Built, Simulated:
		if handled, err := database.recoverDisclosedWithdrawalCost(ctx, manifest, rpc, operation); handled || err != nil {
			return err
		}
		if err := database.MarkPreBroadcastFailed(ctx, operation.ID, operation.Status, "prebroadcast_restart_reobserve_required"); err != nil {
			return err
		}
		return database.releaseWithdrawalCost(ctx, operation.ID)
	case Signed, BroadcastIntent:
		return database.land(ctx, rpc, operation)
	case Confirmed, Reconciling:
		return database.reconcile(ctx, manifest, rpc, operation)
	default:
		return fmt.Errorf("unsupported nonterminal status: %s", operation.Status)
	}
}

// land resends the persisted wire through chain.Land until it lands, fails on
// chain or its blockhash expires. The bytes are the row's, owned by their
// hash; a signed row records broadcast intent before its first send, and a
// row that already recorded it resends the same bytes, which cannot spend
// twice.
func (d *Database) land(ctx context.Context, rpc *chain.Client, operation PersistedOperation) error {
	wire, err := chain.OwnSignedWire(operation.SignedWire, operation.SignedWireSHA256)
	var signature []byte
	if err == nil {
		_, signature, err = splitSignedWire(wire.Bytes())
	}
	if err != nil || operation.LastValidBlockHeight <= 0 {
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "incomplete_persisted_signed_wire")
	}
	out, err := chain.Land(ctx, rpc, chain.Attempt{
		Wire: wire.Bytes(), Signature: encodeBase58(signature),
		LastValidBlockHeight: uint64(operation.LastValidBlockHeight), Required: chain.Confirmed,
	}, chain.LandResendEvery, func(ctx context.Context) error {
		if operation.Status != Signed {
			return nil
		}
		if err := d.MarkBroadcastIntent(ctx, operation.ID); err != nil {
			return err
		}
		operation.Status = BroadcastIntent
		return nil
	})
	if err != nil {
		return unavailable(err)
	}
	switch {
	case out.Kind == chain.Expired:
		if err := d.MarkExpiredAbsentFailed(ctx, operation.ID, operation.Status, out); err != nil {
			return err
		}
		return d.releaseWithdrawalCost(ctx, operation.ID)
	case operation.Status == Signed:
		return d.MarkManualRecovery(ctx, operation.ID, Signed, "signed_signature_found_before_broadcast_intent")
	case out.Kind == chain.Failed:
		if err := d.recoverConfirmedFailure(ctx, rpc, operation); err != nil {
			return err
		}
		return d.settleWithdrawalCost(ctx, rpc, operation.ID)
	}
	return d.MarkConfirmed(ctx, operation.ID, operation.Status, int64(out.Slot))
}

func (d *Database) reconcile(ctx context.Context, manifest RouteManifest, rpc *chain.Client, operation PersistedOperation) error {
	status, err := signatureStatus(ctx, rpc, operation.TransactionSignature)
	if err != nil {
		return err
	}
	switch status {
	case signatureFailed:
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "finalization_transaction_error")
	case signatureFinalized:
	default:
		return nil
	}
	expected, err := decodeExpectedEffectsOnManifest(manifest, operation.ExpectedEffects)
	if err != nil {
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "invalid_expected_effects")
	}
	var receipt ConfirmedTransactionEvidence
	switch {
	case expected.Initialization != nil:
		receipt, err = manifest.observeFinalizedKaminoInitialization(ctx, rpc, *expected.Initialization, operation)
	case expected.Rollover != nil:
		receipt, err = manifest.observeFinalizedKaminoTermRollover(ctx, rpc, *expected.Rollover, operation)
	default:
		receipt, err = finalizedTransaction(ctx, rpc, operation.TransactionSignature)
	}
	if fault := (rolloverReceiptFault{}); errors.As(err, &fault) {
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "term_rollover_receipt_differs")
	}
	if err != nil {
		return err
	}
	if receipt.Slot != operation.ConfirmedSlot {
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "confirmed_transaction_slot_mismatch")
	}
	if expected.ForeignCustodyRaw != nil {
		if err := proveForeignSweep(ctx, d, rpc, manifest.vault, expected, &receipt); err != nil {
			var fault foreignAccountingFault
			if errors.As(err, &fault) {
				return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "foreign_inflow_unexplained")
			}
			return err
		}
	}
	reconciliation, effects, err := reconcileConfirmedTransactionOnManifest(manifest, expected, receipt)
	if err != nil {
		return d.MarkManualRecovery(ctx, operation.ID, operation.Status, "exact_effect_reconciliation_failed")
	}
	if err := d.settleWithdrawalCost(ctx, rpc, operation.ID); err != nil {
		return err
	}
	return d.MarkReconciled(ctx, operation.ID, reconciliation, effects)
}

func sha256Bytes(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func simulationJSON(simulation SimulationResult) (string, error) {
	encoded, err := json.Marshal(simulation)
	return string(encoded), err
}
