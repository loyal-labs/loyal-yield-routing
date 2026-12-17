package squads

import (
	"encoding/binary"
	"errors"

	"github.com/solana-foundation/solana-go/v2"
)

const (
	policyCreationInternalFundTransfer byte = 0
	policyCreationSpendingLimit        byte = 1
	policyCreationProgramInteraction   byte = 4

	policyPayloadInternalFundTransfer byte = 0
	policyPayloadSpendingLimit        byte = 2

	expirationTimestampTag byte = 0
)

// Voltr Earn MAX constants pinned by Policy B (zero Kamino constraints on agent).
var (
	VoltrProgramID = solana.MustPublicKeyFromBase58("vVoLTRjQmtFpiYoegx285Ze4gsLJ8ZxgFKVcuvmG1a8")
	EarnMaxVault   = solana.MustPublicKeyFromBase58("HXtk15EA5pBg3rSKxBm8sWPExScPkTknSRp37fXNHgNA")
	USDCMint       = solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")

	VoltrDepositVaultDisc         = []byte{126, 224, 21, 255, 228, 53, 117, 33}
	VoltrRequestWithdrawVaultDisc = []byte{248, 225, 47, 22, 116, 144, 23, 143}
	VoltrWithdrawVaultDisc        = []byte{135, 7, 237, 120, 149, 94, 95, 7}
)

type EncodedSettingsAction struct {
	PolicyPDA solana.PublicKey
	Bytes     []byte
}

func appendSignerAndExpiryTail(out []byte, delegate solana.PublicKey, expiresUnix *int64) []byte {
	// signers: Vec<SmartAccountSigner> (1 signer with FullPermissions)
	out = binary.LittleEndian.AppendUint32(out, 1)
	out = append(out, delegate[:]...)
	out = append(out, FullPermissions)
	// threshold: u16 = 1, time_lock: u32 = 0, start_timestamp: Option<i64> = None
	out = binary.LittleEndian.AppendUint16(out, 1)
	out = binary.LittleEndian.AppendUint32(out, 0)
	out = append(out, noStartTimestamp)
	// expiration_args: Option<PolicyExpirationArgs>
	if expiresUnix != nil && *expiresUnix > 0 {
		out = append(out, 1, expirationTimestampTag)
		out = binary.LittleEndian.AppendUint64(out, uint64(*expiresUnix))
	} else {
		out = append(out, noExpirationArgs)
	}
	return out
}

type InternalTransferPolicyParams struct {
	Settings           solana.PublicKey
	PolicySeed         uint64
	Delegate           solana.PublicKey
	SourceIndices      []uint8
	DestinationIndices []uint8
	AllowedMints       []solana.PublicKey
	ExpiresUnix        *int64
}

// EncodeInternalFundTransferPolicyAction builds a Squads SettingsAction::PolicyCreate
// for Policy A (InternalFundTransfer between Vaults 0, 1, and 2 for USDC).
func EncodeInternalFundTransferPolicyAction(p InternalTransferPolicyParams) (EncodedSettingsAction, error) {
	if p.Settings.IsZero() || p.Delegate.IsZero() || p.PolicySeed == 0 {
		return EncodedSettingsAction{}, errors.New("internal transfer policy requires settings, delegate, and non-zero seed")
	}
	src := p.SourceIndices
	if len(src) == 0 {
		src = []uint8{0, 1, 2}
	}
	dst := p.DestinationIndices
	if len(dst) == 0 {
		dst = []uint8{0, 1, 2}
	}
	mints := p.AllowedMints
	if len(mints) == 0 {
		mints = []solana.PublicKey{USDCMint}
	}
	policyPDA, _, err := PolicyAddress(p.Settings, p.PolicySeed)
	if err != nil {
		return EncodedSettingsAction{}, err
	}

	var out []byte
	out = append(out, settingsActionPolicyCreate)
	out = binary.LittleEndian.AppendUint64(out, p.PolicySeed)
	out = append(out, policyCreationInternalFundTransfer)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(src)))
	out = append(out, src...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(dst)))
	out = append(out, dst...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(mints)))
	for _, m := range mints {
		out = append(out, m[:]...)
	}
	out = appendSignerAndExpiryTail(out, p.Delegate, p.ExpiresUnix)
	return EncodedSettingsAction{PolicyPDA: policyPDA, Bytes: out}, nil
}

type EarnMaxVoltrPolicyParams struct {
	Settings        solana.PublicKey
	PolicySeed      uint64
	Delegate        solana.PublicKey
	Vault2          solana.PublicKey
	Vault2USDCATA   solana.PublicKey
	Vault2LPATA     solana.PublicKey
	Vault2EscrowLP  solana.PublicKey
	Vault2Receipt   solana.PublicKey
	VoltrVault      solana.PublicKey
	ExpiresUnix     *int64
}

// EncodeEarnMaxVoltrPolicyAction builds Policy B: a compact ProgramInteraction
// policy on Vault 2 strictly pinning Voltr deposit_vault, request_withdraw_vault,
// and withdraw_vault to the user's own Vault 2 accounts (zero Kamino constraints).
func EncodeEarnMaxVoltrPolicyAction(p EarnMaxVoltrPolicyParams) (EncodedSettingsAction, error) {
	if p.Settings.IsZero() || p.Delegate.IsZero() || p.PolicySeed == 0 || p.Vault2.IsZero() || p.Vault2USDCATA.IsZero() || p.Vault2LPATA.IsZero() || p.Vault2Receipt.IsZero() {
		return EncodedSettingsAction{}, errors.New("earn max voltr policy requires settings, delegate, seed, and user Vault 2 accounts")
	}
	voltrVault := p.VoltrVault
	if voltrVault.IsZero() {
		voltrVault = EarnMaxVault
	}
	policyPDA, _, err := PolicyAddress(p.Settings, p.PolicySeed)
	if err != nil {
		return EncodedSettingsAction{}, err
	}

	constraints := []InstructionConstraintView{
		// Constraint 0: Voltr deposit_vault (Vault 2 USDC -> Vault 2 LP ATA only)
		{
			ProgramID: VoltrProgramID,
			AccountConstraints: []AccountConstraintView{
				{AccountIndex: 0, Pubkeys: []solana.PublicKey{p.Vault2}},
				{AccountIndex: 2, Pubkeys: []solana.PublicKey{voltrVault}},
				{AccountIndex: 5, Pubkeys: []solana.PublicKey{p.Vault2USDCATA}},
				{AccountIndex: 8, Pubkeys: []solana.PublicKey{p.Vault2LPATA}},
			},
			DataConstraints: []DataConstraintView{
				{DataOffset: 0, DataValue: DataValueView{Kind: ValueBytes, Bytes: VoltrDepositVaultDisc}, Operator: OpEquals},
			},
		},
		// Constraint 1: Voltr request_withdraw_vault (Vault 2 LP -> Vault 2 Escrow LP + Receipt only)
		{
			ProgramID: VoltrProgramID,
			AccountConstraints: []AccountConstraintView{
				{AccountIndex: 1, Pubkeys: []solana.PublicKey{p.Vault2}},
				{AccountIndex: 3, Pubkeys: []solana.PublicKey{voltrVault}},
				{AccountIndex: 5, Pubkeys: []solana.PublicKey{p.Vault2LPATA}},
				{AccountIndex: 6, Pubkeys: []solana.PublicKey{p.Vault2EscrowLP}},
				{AccountIndex: 7, Pubkeys: []solana.PublicKey{p.Vault2Receipt}},
			},
			DataConstraints: []DataConstraintView{
				{DataOffset: 0, DataValue: DataValueView{Kind: ValueBytes, Bytes: VoltrRequestWithdrawVaultDisc}, Operator: OpEquals},
			},
		},
		// Constraint 2: Voltr withdraw_vault claim (Vault 2 Escrow -> Vault 2 USDC ATA only)
		{
			ProgramID: VoltrProgramID,
			AccountConstraints: []AccountConstraintView{
				{AccountIndex: 0, Pubkeys: []solana.PublicKey{p.Vault2}},
				{AccountIndex: 2, Pubkeys: []solana.PublicKey{voltrVault}},
				{AccountIndex: 8, Pubkeys: []solana.PublicKey{p.Vault2USDCATA}},
				{AccountIndex: 9, Pubkeys: []solana.PublicKey{p.Vault2Receipt}},
			},
			DataConstraints: []DataConstraintView{
				{DataOffset: 0, DataValue: DataValueView{Kind: ValueBytes, Bytes: VoltrWithdrawVaultDisc}, Operator: OpEquals},
			},
		},
	}

	compactPayload, err := encodeCompactProgramInteractionCreation(2, constraints)
	if err != nil {
		return EncodedSettingsAction{}, err
	}
	var out []byte
	out = append(out, settingsActionPolicyCreate)
	out = binary.LittleEndian.AppendUint64(out, p.PolicySeed)
	out = append(out, compactPayload...)
	out = appendSignerAndExpiryTail(out, p.Delegate, p.ExpiresUnix)
	return EncodedSettingsAction{PolicyPDA: policyPDA, Bytes: out}, nil
}

func encodeCompactProgramInteractionCreation(accountIndex uint8, constraints []InstructionConstraintView) ([]byte, error) {
	if len(constraints) == 0 || len(constraints) > 20 {
		return nil, errors.New("compact program interaction policy needs 1..20 constraints")
	}
	var table []solana.PublicKey
	index := func(key solana.PublicKey) (uint8, error) {
		for i, existing := range table {
			if existing == key {
				return uint8(i), nil
			}
		}
		if len(table) >= 240 {
			return 0, errors.New("pubkey table overflow")
		}
		table = append(table, key)
		return uint8(len(table) - 1), nil
	}

	var body []byte
	body = append(body, uint8(len(constraints)))
	for _, constraint := range constraints {
		progIdx, err := index(constraint.ProgramID)
		if err != nil {
			return nil, err
		}
		body = append(body, progIdx, uint8(len(constraint.AccountConstraints)))
		for _, ac := range constraint.AccountConstraints {
			body = append(body, ac.AccountIndex, 0, uint8(len(ac.Pubkeys)))
			for _, k := range ac.Pubkeys {
				ki, err := index(k)
				if err != nil {
					return nil, err
				}
				body = append(body, ki)
			}
			if ac.Owner == nil {
				body = append(body, 0)
			} else {
				oi, err := index(*ac.Owner)
				if err != nil {
					return nil, err
				}
				body = append(body, 1, oi)
			}
		}
		body = append(body, uint8(len(constraint.DataConstraints)))
		if body, err = appendDataConstraintValues(body, constraint.DataConstraints); err != nil {
			return nil, err
		}
	}
	body = append(body, noPreHook, noPostHook, noSpendingLimits)

	var out []byte
	out = append(out, policyCreationProgramInteraction, accountIndex, uint8(len(table)))
	for _, k := range table {
		out = append(out, k[:]...)
	}
	out = append(out, body...)
	return out, nil
}

type SpendingLimitPolicyParams struct {
	Settings           solana.PublicKey
	PolicySeed         uint64
	Delegate           solana.PublicKey
	SourceAccountIndex uint8 // 0 = Cash (Vault 0)
	Mint               solana.PublicKey
	StartUnix          int64
	ExpiresUnix        *int64
	Period             uint8 // PeriodDaily = 1
	MaxPerPeriodRaw    uint64
	MaxPerUseRaw       uint64
	Destinations       []solana.PublicKey // empty = Policy C1 open cap; non-empty = Policy C2 allowlist
}

// EncodeSpendingLimitPolicyAction builds Policy C1 (open daily cap when
// Destinations is empty) or Policy C2 (trusted destinations allowlist).
func EncodeSpendingLimitPolicyAction(p SpendingLimitPolicyParams) (EncodedSettingsAction, error) {
	if p.Settings.IsZero() || p.Delegate.IsZero() || p.PolicySeed == 0 || p.MaxPerPeriodRaw == 0 || p.MaxPerUseRaw == 0 {
		return EncodedSettingsAction{}, errors.New("spending limit policy requires settings, delegate, seed, and positive caps")
	}
	if p.MaxPerUseRaw > p.MaxPerPeriodRaw {
		return EncodedSettingsAction{}, errors.New("max_per_use cannot exceed max_per_period")
	}
	mint := p.Mint
	if mint.IsZero() {
		mint = USDCMint
	}
	policyPDA, _, err := PolicyAddress(p.Settings, p.PolicySeed)
	if err != nil {
		return EncodedSettingsAction{}, err
	}

	var out []byte
	out = append(out, settingsActionPolicyCreate)
	out = binary.LittleEndian.AppendUint64(out, p.PolicySeed)
	out = append(out, policyCreationSpendingLimit)
	out = append(out, mint[:]...)
	out = append(out, p.SourceAccountIndex)
	// TimeConstraints: start(i64), expiration(Option<i64>), period(PeriodV2), accumulate_unused(bool)
	out = binary.LittleEndian.AppendUint64(out, uint64(p.StartUnix))
	if p.ExpiresUnix != nil && *p.ExpiresUnix > 0 {
		out = append(out, 1)
		out = binary.LittleEndian.AppendUint64(out, uint64(*p.ExpiresUnix))
	} else {
		out = append(out, 0)
	}
	out = append(out, p.Period, 0) // accumulate_unused = false
	// QuantityConstraints: max_per_period(u64), max_per_use(u64), enforce_exact_quantity(bool)
	out = binary.LittleEndian.AppendUint64(out, p.MaxPerPeriodRaw)
	out = binary.LittleEndian.AppendUint64(out, p.MaxPerUseRaw)
	out = append(out, 0) // enforce_exact_quantity = false
	// usage_state: Option<UsageState> = None
	out = append(out, 0)
	// destinations: Vec<Pubkey>
	out = binary.LittleEndian.AppendUint32(out, uint32(len(p.Destinations)))
	for _, d := range p.Destinations {
		out = append(out, d[:]...)
	}
	out = appendSignerAndExpiryTail(out, p.Delegate, p.ExpiresUnix)
	return EncodedSettingsAction{PolicyPDA: policyPDA, Bytes: out}, nil
}

// EncodePolicyRemoveAction builds SettingsAction::PolicyRemove { policy } (tag 9).
func EncodePolicyRemoveAction(policyPDA solana.PublicKey) (EncodedSettingsAction, error) {
	if policyPDA.IsZero() {
		return EncodedSettingsAction{}, errors.New("policy PDA is required")
	}
	out := make([]byte, 0, 33)
	out = append(out, settingsActionPolicyRemove)
	out = append(out, policyPDA[:]...)
	return EncodedSettingsAction{PolicyPDA: policyPDA, Bytes: out}, nil
}

// BuildSettingsSyncInstruction wraps one or more EncodedSettingsActions into a
// single user-signed execute_settings_transaction_sync instruction (enabling
// Policy A + Policy B setup in 1 signature, or trustless PolicyRemove).
func BuildSettingsSyncInstruction(settings, authority, rentPayer solana.PublicKey, actions []EncodedSettingsAction) (Instruction, error) {
	if settings.IsZero() || authority.IsZero() || len(actions) == 0 {
		return Instruction{}, errors.New("settings sync instruction requires settings, authority, and >=1 action")
	}
	if rentPayer.IsZero() {
		rentPayer = authority
	}
	data := append([]byte(nil), ExecuteSettingsTransactionSyncDiscriminator[:]...)
	data = append(data, syncSignerCount)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(actions)))
	accounts := []solana.AccountMeta{
		{PublicKey: settings, IsWritable: true},
		{PublicKey: rentPayer, IsSigner: true, IsWritable: true},
		{PublicKey: solana.SystemProgramID},
		{PublicKey: ProgramID},
		{PublicKey: authority, IsSigner: true},
	}
	for _, act := range actions {
		data = append(data, act.Bytes...)
		if !act.PolicyPDA.IsZero() {
			accounts = append(accounts, solana.AccountMeta{PublicKey: act.PolicyPDA, IsWritable: true})
		}
	}
	data = append(data, noMemo)
	return Instruction{ProgramID: ProgramID, Accounts: accounts, Data: data}, nil
}

type ExecuteInternalTransferParams struct {
	Policy           solana.PublicKey
	Signer           solana.PublicKey
	Settings         solana.PublicKey
	SourceIndex      uint8
	DestinationIndex uint8
	SourceATA        solana.PublicKey
	DestinationATA   solana.PublicKey
	Mint             solana.PublicKey
	Decimals         uint8
	AmountRaw        uint64
	TokenProgram     solana.PublicKey
}

// ExecuteInternalFundTransfer builds execute_transaction_sync_v2 using Policy A
// (SyncPayload::Policy(InternalFundTransfer)) signed by Loyal's KMS Co-Signer.
func ExecuteInternalFundTransfer(p ExecuteInternalTransferParams) (Instruction, error) {
	if p.Policy.IsZero() || p.Signer.IsZero() || p.Settings.IsZero() || p.SourceATA.IsZero() || p.DestinationATA.IsZero() || p.AmountRaw == 0 {
		return Instruction{}, errors.New("invalid internal fund transfer execution params")
	}
	sourceVault, _, err := SmartAccountAddress(p.Settings, p.SourceIndex)
	if err != nil {
		return Instruction{}, err
	}
	mint := p.Mint
	if mint.IsZero() {
		mint = USDCMint
	}
	tokenProg := p.TokenProgram
	if tokenProg.IsZero() {
		tokenProg = solana.TokenProgramID
	}

	data := append([]byte(nil), ExecuteTransactionSyncV2Discriminator[:]...)
	data = append(data, p.SourceIndex, syncSignerCount, syncPayloadPolicy, policyPayloadInternalFundTransfer)
	data = append(data, p.SourceIndex, p.DestinationIndex)
	data = append(data, mint[:]...)
	data = append(data, p.Decimals)
	data = binary.LittleEndian.AppendUint64(data, p.AmountRaw)

	accounts := []solana.AccountMeta{
		{PublicKey: p.Policy, IsWritable: true},
		{PublicKey: ProgramID},
		{PublicKey: p.Signer, IsSigner: true},
		{PublicKey: sourceVault},
		{PublicKey: p.SourceATA, IsWritable: true},
		{PublicKey: p.DestinationATA, IsWritable: true},
		{PublicKey: mint},
		{PublicKey: tokenProg},
	}
	return Instruction{ProgramID: ProgramID, Accounts: accounts, Data: data}, nil
}

type ExecuteSpendingLimitParams struct {
	Policy         solana.PublicKey
	Signer         solana.PublicKey
	Settings       solana.PublicKey
	AccountIndex   uint8 // 0 = Cash (Vault 0)
	SourceATA      solana.PublicKey
	Destination    solana.PublicKey // owner pubkey (or destination token account)
	DestinationATA solana.PublicKey
	Mint           solana.PublicKey
	Decimals       uint8
	AmountRaw      uint64
	TokenProgram   solana.PublicKey
}

// ExecuteSpendingLimit builds execute_transaction_sync_v2 using Policy C1/C2
// (SyncPayload::Policy(SpendingLimit)) signed by Loyal's KMS Co-Signer.
func ExecuteSpendingLimit(p ExecuteSpendingLimitParams) (Instruction, error) {
	if p.Policy.IsZero() || p.Signer.IsZero() || p.Settings.IsZero() || p.SourceATA.IsZero() || p.DestinationATA.IsZero() || p.AmountRaw == 0 {
		return Instruction{}, errors.New("invalid spending limit execution params")
	}
	sourceVault, _, err := SmartAccountAddress(p.Settings, p.AccountIndex)
	if err != nil {
		return Instruction{}, err
	}
	mint := p.Mint
	if mint.IsZero() {
		mint = USDCMint
	}
	tokenProg := p.TokenProgram
	if tokenProg.IsZero() {
		tokenProg = solana.TokenProgramID
	}
	dest := p.Destination
	if dest.IsZero() {
		dest = p.DestinationATA
	}

	data := append([]byte(nil), ExecuteTransactionSyncV2Discriminator[:]...)
	data = append(data, p.AccountIndex, syncSignerCount, syncPayloadPolicy, policyPayloadSpendingLimit)
	// SquadsSpendingLimitPayload: amount (u64 LE), destination (Pubkey), decimals (u8).
	data = binary.LittleEndian.AppendUint64(data, p.AmountRaw)
	data = append(data, dest[:]...)
	data = append(data, p.Decimals)

	accounts := []solana.AccountMeta{
		{PublicKey: p.Policy, IsWritable: true},
		{PublicKey: ProgramID},
		{PublicKey: p.Signer, IsSigner: true},
		{PublicKey: sourceVault},
		{PublicKey: p.SourceATA, IsWritable: true},
		{PublicKey: p.DestinationATA, IsWritable: true},
		{PublicKey: mint},
		{PublicKey: tokenProg},
	}
	return Instruction{ProgramID: ProgramID, Accounts: accounts, Data: data}, nil
}
