-- Kamino term rollover journals its roll-over step through the existing operation journal.
ALTER TABLE loyal_yield.multiply_operations
    DROP CONSTRAINT IF EXISTS multiply_operations_action_check;

ALTER TABLE loyal_yield.multiply_operations
    ADD CONSTRAINT multiply_operations_action_check CHECK (action IN (
        'request_withdrawal', 'cancel_withdrawal', 'deposit_claim_asset',
        'swap_claim_to_collateral', 'deposit_collateral', 'borrow_debt',
        'swap_debt_to_collateral', 'withdraw_collateral', 'swap_collateral_to_debt',
        'repay_debt', 'withdraw_remaining_collateral', 'swap_collateral_to_claim', 'claim',
        'HOLD', 'RECOVER_TRANSACTION', 'VOLTR_ALLOCATE_TO_SQUADS',
        'SWAP_USDC_TO_PRIME_STEP', 'SWAP_PRIME_TO_USDC_STEP',
        'OPEN_PRIME_USDC_STEP', 'DELEVER_PRIME_USDC_STEP',
        'SWAP_STABLE_TO_COLLATERAL_STEP', 'SWAP_COLLATERAL_TO_STABLE_STEP',
        'SWAP_DEBT_TO_COLLATERAL_STEP', 'SWAP_COLLATERAL_TO_DEBT_STEP',
        'SWAP_USDC_TO_DEBT_STEP', 'SWAP_DEBT_TO_USDC_STEP',
        'OPEN_ROUTE_STEP', 'DELEVER_ROUTE_STEP',
        'STAGE_SQUADS_TO_VOLTR', 'VOLTR_RESTORE_IDLE', 'REPORT_NAV',
        'HOLD_MANUAL_RECOVERY', 'HOLD_CLEARED',
        'POLICY_SETUP_PREFUND', 'POLICY_SETUP_CREATE', 'INITIALIZE_KAMINO_OBLIGATION', 'PAY_PERFORMANCE_FEE', 'KAMINO_TERM_ROLLOVER'
    )) NOT VALID;
ALTER TABLE loyal_yield.multiply_operations
    VALIDATE CONSTRAINT multiply_operations_action_check;

ALTER TABLE loyal_yield.multiply_operations
    DROP CONSTRAINT IF EXISTS multiply_operations_backyard_action_scope;

ALTER TABLE loyal_yield.multiply_operations
    ADD CONSTRAINT multiply_operations_backyard_action_scope CHECK (
        (engine_version = 'backyard_rwa_v1') = (action IN (
            'HOLD', 'RECOVER_TRANSACTION', 'VOLTR_ALLOCATE_TO_SQUADS',
            'SWAP_USDC_TO_PRIME_STEP', 'SWAP_PRIME_TO_USDC_STEP',
            'OPEN_PRIME_USDC_STEP', 'DELEVER_PRIME_USDC_STEP',
            'SWAP_STABLE_TO_COLLATERAL_STEP', 'SWAP_COLLATERAL_TO_STABLE_STEP',
            'SWAP_DEBT_TO_COLLATERAL_STEP', 'SWAP_COLLATERAL_TO_DEBT_STEP',
            'SWAP_USDC_TO_DEBT_STEP', 'SWAP_DEBT_TO_USDC_STEP',
            'OPEN_ROUTE_STEP', 'DELEVER_ROUTE_STEP',
            'STAGE_SQUADS_TO_VOLTR', 'VOLTR_RESTORE_IDLE', 'REPORT_NAV',
            'HOLD_MANUAL_RECOVERY', 'HOLD_CLEARED',
            'POLICY_SETUP_PREFUND', 'POLICY_SETUP_CREATE', 'INITIALIZE_KAMINO_OBLIGATION', 'PAY_PERFORMANCE_FEE', 'KAMINO_TERM_ROLLOVER'
        ))
    ) NOT VALID;
ALTER TABLE loyal_yield.multiply_operations
    VALIDATE CONSTRAINT multiply_operations_backyard_action_scope;
