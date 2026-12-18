-- Backyard signs Solana v1 (SIMD-0385) transactions up to MaxTransactionSizeV1 (4096 bytes).
-- Migration 0140 inherited the legacy/v0 1232-byte packet cap on
-- backyard_withdrawal_cost_operations.signed_wire, rejecting atomic delever/swap steps.
SET LOCAL lock_timeout = '5s';

ALTER TABLE loyal_yield.backyard_withdrawal_cost_operations
    DROP CONSTRAINT backyard_withdrawal_cost_operations_signed_wire_check,
    ADD CONSTRAINT backyard_withdrawal_cost_operations_signed_wire_check
        CHECK (octet_length(signed_wire) BETWEEN 1 AND 4096) NOT VALID;

ALTER TABLE loyal_yield.backyard_withdrawal_cost_operations
    VALIDATE CONSTRAINT backyard_withdrawal_cost_operations_signed_wire_check;
