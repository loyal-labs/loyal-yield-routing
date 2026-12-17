use borsh::BorshSerialize;
use solana_sdk::{
    instruction::{AccountMeta, Instruction},
    pubkey::Pubkey,
    signature::Keypair,
    signer::Signer,
};
use squads_test_harness::{
    create_funded_squads_test_context, derive_squads_policy, derive_squads_vault,
    execute_squads_internal_fund_transfer_instruction,
    execute_squads_spending_limit_withdrawal_instruction, get_spl_token_amount,
    remove_squads_policy_instruction, seed_spl_mint_if_missing, seed_spl_token_account,
    try_send_instructions, LAMPORTS_PER_SOL, SQUADS_EXECUTE_TRANSACTION_SYNC_V2_DISCRIMINATOR,
    SQUADS_FULL_PERMISSIONS_MASK, SQUADS_SMART_ACCOUNT_PROGRAM_ID, SQUADS_SYNC_SIGNER_COUNT,
    USDC_DECIMALS, USDC_MINT,
};

fn anchor_disc(name: &str) -> [u8; 8] {
    use solana_sdk::hash::hash;
    let h = hash(format!("global:{name}").as_bytes());
    let mut out = [0u8; 8];
    out.copy_from_slice(&h.to_bytes()[..8]);
    out
}

#[derive(BorshSerialize)]
struct AgentSigner {
    key: Pubkey,
    permissions_mask: u8,
}

#[derive(BorshSerialize)]
struct InternalTransferCreation {
    source_account_indices: Vec<u8>,
    destination_account_indices: Vec<u8>,
    allowed_mints: Vec<Pubkey>,
}

#[derive(BorshSerialize)]
#[allow(dead_code)]
enum PeriodV2 {
    OneTime,
    Daily,
    Weekly,
    Monthly,
    Custom(i64),
}

#[derive(BorshSerialize)]
struct TimeConstraints {
    start: i64,
    expiration: Option<i64>,
    period: PeriodV2,
    accumulate_unused: bool,
}

#[derive(BorshSerialize)]
struct QuantityConstraints {
    max_per_period: u64,
    max_per_use: u64,
    enforce_exact_quantity: bool,
}

#[derive(BorshSerialize)]
struct SpendingLimitCreation {
    mint: Pubkey,
    source_account_index: u8,
    time_constraints: TimeConstraints,
    quantity_constraints: QuantityConstraints,
    usage_state: Option<(u64, i64)>,
    destinations: Vec<Pubkey>,
}

#[derive(BorshSerialize)]
#[allow(dead_code)]
enum CreationPayload {
    InternalFundTransfer(InternalTransferCreation),
    SpendingLimit(SpendingLimitCreation),
}

#[derive(BorshSerialize)]
struct PolicyCreateArgs {
    tag: u8, // 7 = PolicyCreate
    seed: u64,
    payload: CreationPayload,
    signers: Vec<AgentSigner>,
    threshold: u16,
    time_lock: u32,
    start_timestamp: Option<i64>,
    expiration_args: Option<u8>,
}

fn build_policy_create_ix(
    settings: Pubkey,
    authority: Pubkey,
    seed: u64,
    delegate: Pubkey,
    payload: CreationPayload,
) -> (Pubkey, Instruction) {
    let (policy, _) = derive_squads_policy(&settings, seed);
    let mut data = Vec::from(anchor_disc("execute_settings_transaction_sync"));
    SQUADS_SYNC_SIGNER_COUNT.serialize(&mut data).unwrap();
    1u32.serialize(&mut data).unwrap();
    PolicyCreateArgs {
        tag: 7,
        seed,
        payload,
        signers: vec![AgentSigner {
            key: delegate,
            permissions_mask: SQUADS_FULL_PERMISSIONS_MASK,
        }],
        threshold: 1,
        time_lock: 0,
        start_timestamp: None,
        expiration_args: None,
    }
    .serialize(&mut data)
    .unwrap();
    Option::<String>::None.serialize(&mut data).unwrap();

    let ix = Instruction {
        program_id: SQUADS_SMART_ACCOUNT_PROGRAM_ID,
        accounts: vec![
            AccountMeta::new(settings, false),
            AccountMeta::new(authority, true),
            AccountMeta::new_readonly(solana_sdk::system_program::ID, false),
            AccountMeta::new_readonly(SQUADS_SMART_ACCOUNT_PROGRAM_ID, false),
            AccountMeta::new_readonly(authority, true),
            AccountMeta::new(policy, false),
        ],
        data,
    };
    (policy, ix)
}

#[test]
fn agent_policy_a_internal_moves_enforces_vault_isolation_and_blocks_exfiltration() {
    let mut context =
        create_funded_squads_test_context().expect("create funded Squads test context");
    let Some(context) = context.as_mut() else {
        eprintln!("skipping real Squads SBF test; SQUADS_SMART_ACCOUNT_PROGRAM_SO not set");
        return;
    };

    let cosigner = Keypair::new();
    let attacker = Keypair::new();
    context
        .svm
        .airdrop(&cosigner.pubkey(), LAMPORTS_PER_SOL / 5)
        .expect("airdrop cosigner");

    let (vault_0, _) = derive_squads_vault(&context.pool.settings, 0);
    let (vault_1, _) = derive_squads_vault(&context.pool.settings, 1);
    let (vault_2, _) = derive_squads_vault(&context.pool.settings, 2);

    seed_spl_mint_if_missing(&mut context.svm, USDC_MINT, None, USDC_DECIMALS, 0);

    let v0_usdc = Pubkey::new_unique();
    let v1_usdc = Pubkey::new_unique();
    let v2_usdc = Pubkey::new_unique();
    let attacker_usdc = Pubkey::new_unique();
    seed_spl_token_account(&mut context.svm, v0_usdc, USDC_MINT, vault_0, 1_000_000_000);
    seed_spl_token_account(&mut context.svm, v1_usdc, USDC_MINT, vault_1, 0);
    seed_spl_token_account(&mut context.svm, v2_usdc, USDC_MINT, vault_2, 0);
    seed_spl_token_account(&mut context.svm, attacker_usdc, USDC_MINT, attacker.pubkey(), 0);

    // Install Policy A: InternalFundTransfer across Vaults [0, 1, 2], USDC only
    // Squads monotonically assigns policy seeds starting at 1 (settings.policy_seed + 1).
    let (policy_a, create_ix) = build_policy_create_ix(
        context.pool.settings,
        context.wallet_pubkey(),
        1,
        cosigner.pubkey(),
        CreationPayload::InternalFundTransfer(InternalTransferCreation {
            source_account_indices: vec![0, 1, 2],
            destination_account_indices: vec![0, 1, 2],
            allowed_mints: vec![USDC_MINT],
        }),
    );
    try_send_instructions(&mut context.svm, &[create_ix], &context.wallet, &[])
        .expect("user installs Policy A [0,1,2] USDC");

    // 1) Co-Signer moves 250 USDC Cash (0) -> Earn MAX (2)
    let move_0_to_2 = execute_squads_internal_fund_transfer_instruction(
        policy_a,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        2,
        v0_usdc,
        v2_usdc,
        USDC_MINT,
        USDC_DECIMALS,
        250_000_000,
    );
    try_send_instructions(&mut context.svm, &[move_0_to_2], &cosigner, &[])
        .expect("cosigner moves Cash (0) -> Earn MAX (2)");
    assert_eq!(get_spl_token_amount(&context.svm, v2_usdc), 250_000_000);

    // 2) Co-Signer moves 100 USDC Cash (0) -> Earn (1)
    let move_0_to_1 = execute_squads_internal_fund_transfer_instruction(
        policy_a,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        1,
        v0_usdc,
        v1_usdc,
        USDC_MINT,
        USDC_DECIMALS,
        100_000_000,
    );
    try_send_instructions(&mut context.svm, &[move_0_to_1], &cosigner, &[])
        .expect("cosigner moves Cash (0) -> Earn (1)");
    assert_eq!(get_spl_token_amount(&context.svm, v1_usdc), 100_000_000);

    // 3) ADVERSARIAL: Co-Signer tries to exfiltrate USDC from Vault 0 to attacker_usdc!
    let exfiltrate_ix = execute_squads_internal_fund_transfer_instruction(
        policy_a,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        1,
        v0_usdc,
        attacker_usdc, // owned by attacker, NOT vault_1!
        USDC_MINT,
        USDC_DECIMALS,
        50_000_000,
    );
    assert!(
        try_send_instructions(&mut context.svm, &[exfiltrate_ix], &cosigner, &[]).is_err(),
        "Squads Policy A MUST reject exfiltrating USDC to an external attacker account"
    );
    assert_eq!(get_spl_token_amount(&context.svm, attacker_usdc), 0);

    // 4) ADVERSARIAL: Co-Signer tries to invoke execute_settings_transaction_sync as root authority!
    let mut hijack_data = Vec::from(anchor_disc("execute_settings_transaction_sync"));
    SQUADS_SYNC_SIGNER_COUNT.serialize(&mut hijack_data).unwrap();
    0u32.serialize(&mut hijack_data).unwrap();
    Option::<String>::None.serialize(&mut hijack_data).unwrap();
    let hijack_ix = Instruction {
        program_id: SQUADS_SMART_ACCOUNT_PROGRAM_ID,
        accounts: vec![
            AccountMeta::new(context.pool.settings, false),
            AccountMeta::new(cosigner.pubkey(), true),
            AccountMeta::new_readonly(solana_sdk::system_program::ID, false),
            AccountMeta::new_readonly(SQUADS_SMART_ACCOUNT_PROGRAM_ID, false),
            AccountMeta::new_readonly(cosigner.pubkey(), true),
        ],
        data: hijack_data,
    };
    assert!(
        try_send_instructions(&mut context.svm, &[hijack_ix], &cosigner, &[]).is_err(),
        "Agent co-signer MUST NOT be able to execute settings changes"
    );

    // 5) ADVERSARIAL: Co-Signer tries to execute arbitrary SOL transfer from Vault 0 using Policy A!
    let mut sync_data = Vec::from(SQUADS_EXECUTE_TRANSACTION_SYNC_V2_DISCRIMINATOR);
    0u8.serialize(&mut sync_data).unwrap();
    1u8.serialize(&mut sync_data).unwrap();
    0u8.serialize(&mut sync_data).unwrap(); // SyncPayload::Transaction
    Vec::<u8>::new().serialize(&mut sync_data).unwrap();
    let raw_vault_exec = Instruction {
        program_id: SQUADS_SMART_ACCOUNT_PROGRAM_ID,
        accounts: vec![
            AccountMeta::new(policy_a, false),
            AccountMeta::new_readonly(SQUADS_SMART_ACCOUNT_PROGRAM_ID, false),
            AccountMeta::new_readonly(cosigner.pubkey(), true),
        ],
        data: sync_data,
    };
    assert!(
        try_send_instructions(&mut context.svm, &[raw_vault_exec], &cosigner, &[]).is_err(),
        "Agent co-signer MUST NOT bypass Policy A via SyncPayload::Transaction"
    );

    // 6) Trustless on-chain PolicyRemove immediately revokes Policy A
    let remove_ix = remove_squads_policy_instruction(
        context.pool.settings,
        context.wallet_pubkey(),
        policy_a,
    );
    try_send_instructions(&mut context.svm, &[remove_ix], &context.wallet, &[])
        .expect("user removes Policy A on-chain");

    let post_revoke = execute_squads_internal_fund_transfer_instruction(
        policy_a,
        cosigner.pubkey(),
        context.pool.settings,
        2,
        0,
        v2_usdc,
        v0_usdc,
        USDC_MINT,
        USDC_DECIMALS,
        1_000_000,
    );
    assert!(
        try_send_instructions(&mut context.svm, &[post_revoke], &cosigner, &[]).is_err(),
        "Revoked Policy A MUST block further internal transfers"
    );
}

#[test]
fn agent_policy_c1_open_cap_and_c2_trusted_destinations_enforce_hard_bounds() {
    let mut context =
        create_funded_squads_test_context().expect("create funded Squads test context");
    let Some(context) = context.as_mut() else {
        eprintln!("skipping real Squads SBF test; SQUADS_SMART_ACCOUNT_PROGRAM_SO not set");
        return;
    };

    let cosigner = Keypair::new();
    let trusted_dest = Keypair::new();
    let random_dest = Keypair::new();
    let attacker_dest = Keypair::new();
    context
        .svm
        .airdrop(&cosigner.pubkey(), LAMPORTS_PER_SOL / 5)
        .expect("airdrop cosigner");

    // Vault 0 is already funded with 0.5 SOL by create_funded_squads_test_context.
    // Policy C1: Open daily cap (destinations: []) — max 0.05 SOL/tx, 0.08 SOL/day
    let (policy_c1, create_c1) = build_policy_create_ix(
        context.pool.settings,
        context.wallet_pubkey(),
        1,
        cosigner.pubkey(),
        CreationPayload::SpendingLimit(SpendingLimitCreation {
            mint: Pubkey::default(),
            source_account_index: 0,
            time_constraints: TimeConstraints {
                start: 0,
                expiration: None,
                period: PeriodV2::Daily,
                accumulate_unused: false,
            },
            quantity_constraints: QuantityConstraints {
                max_per_period: 80_000_000, // 0.08 SOL/day
                max_per_use: 50_000_000,    // 0.05 SOL/tx
                enforce_exact_quantity: false,
            },
            usage_state: None,
            destinations: vec![], // EMPTY = open to any destination within cap!
        }),
    );
    try_send_instructions(&mut context.svm, &[create_c1], &context.wallet, &[])
        .expect("user installs Policy C1 open cap");

    // Within per-tx cap -> succeeds to arbitrary random_dest
    let ok_open = execute_squads_spending_limit_withdrawal_instruction(
        policy_c1,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        random_dest.pubkey(),
        50_000_000,
    );
    try_send_instructions(&mut context.svm, &[ok_open], &cosigner, &[])
        .expect("open cap allows 0.05 SOL to any address");

    // Exceeds per-tx cap (0.06 > 0.05) -> REJECTED on-chain!
    let over_per_tx = execute_squads_spending_limit_withdrawal_instruction(
        policy_c1,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        random_dest.pubkey(),
        60_000_000,
    );
    assert!(
        try_send_instructions(&mut context.svm, &[over_per_tx], &cosigner, &[]).is_err(),
        "Policy C1 MUST reject withdrawal exceeding max_per_use"
    );

    // Exceeds remaining daily cap (0.05 + 0.04 > 0.08) -> REJECTED on-chain!
    let over_daily = execute_squads_spending_limit_withdrawal_instruction(
        policy_c1,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        random_dest.pubkey(),
        40_000_000,
    );
    assert!(
        try_send_instructions(&mut context.svm, &[over_daily], &cosigner, &[]).is_err(),
        "Policy C1 MUST reject withdrawal exceeding remaining daily cap"
    );

    // Policy C2: Trusted destination allowlist (higher cap: 0.30 SOL/day, locked to trusted_dest only!)
    let (policy_c2, create_c2) = build_policy_create_ix(
        context.pool.settings,
        context.wallet_pubkey(),
        2,
        cosigner.pubkey(),
        CreationPayload::SpendingLimit(SpendingLimitCreation {
            mint: Pubkey::default(),
            source_account_index: 0,
            time_constraints: TimeConstraints {
                start: 0,
                expiration: None,
                period: PeriodV2::Daily,
                accumulate_unused: false,
            },
            quantity_constraints: QuantityConstraints {
                max_per_period: 300_000_000,
                max_per_use: 300_000_000,
                enforce_exact_quantity: false,
            },
            usage_state: None,
            destinations: vec![trusted_dest.pubkey()],
        }),
    );
    try_send_instructions(&mut context.svm, &[create_c2], &context.wallet, &[])
        .expect("user installs Policy C2 trusted destinations");

    // Trusted destination succeeds
    let ok_trusted = execute_squads_spending_limit_withdrawal_instruction(
        policy_c2,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        trusted_dest.pubkey(),
        200_000_000,
    );
    try_send_instructions(&mut context.svm, &[ok_trusted], &cosigner, &[])
        .expect("Policy C2 allows trusted destination within cap");

    // ADVERSARIAL: Untrusted attacker_dest REJECTED on-chain by Policy C2!
    let evil_untrusted = execute_squads_spending_limit_withdrawal_instruction(
        policy_c2,
        cosigner.pubkey(),
        context.pool.settings,
        0,
        attacker_dest.pubkey(),
        10_000_000,
    );
    assert!(
        try_send_instructions(&mut context.svm, &[evil_untrusted], &cosigner, &[]).is_err(),
        "Policy C2 MUST reject any destination outside its allowlist"
    );
}
