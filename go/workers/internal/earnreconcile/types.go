package earnreconcile

import "time"

// PreObserverCutoffUTC is when the Go Earn observer went live on loyal-main.
// Active positions created on or after this timestamp have zero principal drift.
const PreObserverCutoffUTC = "2026-10-06T00:00:00Z"

// DefaultMinExcessRaw is $1.00 in micro-USD stablecoin units.
const DefaultMinExcessRaw int64 = 1_000_000

// DefaultPostToleranceRaw is $0.10 in micro-USD units, allowing minor swap or
// rounding residuals while still flagging any material unexplained principal.
const DefaultPostToleranceRaw int64 = 100_000

// Status classifies the outcome of auditing one Earn vault.
type Status string

const (
	StatusCleanRepair             Status = "clean_repair"
	StatusCleanUnanchoredCleanup  Status = "clean_unanchored_cleanup"
	StatusCleanSplitConsolidation Status = "clean_split_consolidation"
	StatusAlreadyClean            Status = "already_clean"
	StatusNeedsReview             Status = "needs_review"
)

// FlowKind distinguishes backfilled deposits from withdrawals.
type FlowKind string

const (
	FlowDeposit    FlowKind = "deposit"
	FlowWithdrawal FlowKind = "withdrawal"
)

// VaultScope identifies one retail Earn vault owned by a wallet.
type VaultScope struct {
	Settings      string `json:"settings"`
	VaultIndex    int16  `json:"vault_index"`
	VaultPubkey   string `json:"vault_pubkey"`
	WalletAddress string `json:"wallet_address"`
}

// PositionRow mirrors the fields of loyal_yield.user_yield_positions needed
// for ledger replay, ownership resolution, and atomic principal updates.
type PositionRow struct {
	ID                    int64
	WalletAddress         string
	SmartAccountAddress   string
	Settings              string
	VaultIndex            int16
	VaultPubkey           string
	PolicyID              int64
	PolicyAccount         string
	PolicySeed            int64
	InitialReserve        string
	InitialMarket         *string
	InitialLiquidityMint  string
	DepositMint           string
	PrincipalAmountRaw    int64
	FirstDepositSignature string
	LastDepositSignature  string
	LastConfirmedSlot     int64
	Status                string
	CreatedAt             time.Time
	CurrentReserve        string
	CurrentMarket         *string
	CurrentLiquidityMint  string
	CurrentAmountRaw      int64
	CurrentObservedSlot   int64
	CurrentObservedAt     time.Time
	LastHoldingEventID    *int64
}

// DepositRow mirrors loyal_yield.user_yield_position_deposits.
type DepositRow struct {
	ID                 int64
	Signature          string
	PolicySignature    string
	ConfirmedSlot      int64
	PolicyID           int64
	PolicyAccount      string
	PolicySeed         int64
	TargetReserve      string
	Market             *string
	LiquidityMint      string
	DepositMint        string
	PrincipalAmountRaw int64
	ConfirmedAt        time.Time
}

// WithdrawalRow mirrors loyal_yield.user_yield_position_withdrawals.
type WithdrawalRow struct {
	ID                 int64
	Signature          string
	ConfirmedSlot      int64
	PolicyID           int64
	PolicyAccount      string
	PolicySeed         int64
	TargetReserve      string
	Market             *string
	LiquidityMint      string
	WithdrawnAmountRaw int64
	SourceType         *string
	Mode               string
	ConfirmedAt        time.Time
}

// HoldingEventRow mirrors loyal_yield.user_yield_position_holding_events.
type HoldingEventRow struct {
	ID                 int64
	PositionID         int64
	EventType          string
	Reserve            string
	Market             *string
	LiquidityMint      string
	AmountRaw          int64
	PrincipalDeltaRaw  *int64
	HoldingDeltaRaw    *int64
	ObservedSlot       int64
	ObservedAt         time.Time
	SourceSignature    *string
	SourceDepositID    *int64
	SourceWithdrawalID *int64
	SourceSnapshotID   *int64
}

// SettlementRow represents a verified empty-vault settlement event matching
// webapp/earnings_store.go's settlementsQ contract.
type SettlementRow struct {
	HoldingEventID int64
	PositionID     int64
	ObservedAt     time.Time
	ObservedSlot   int64
	LiquidityMint  string
}

// VaultLedger holds all DB ledger state for one VaultScope.
type VaultLedger struct {
	Scope                    VaultScope
	Positions                []PositionRow
	Deposits                 []DepositRow
	Withdrawals              []WithdrawalRow
	HoldingEvents            []HoldingEventRow
	Settlements              []SettlementRow
	UnscopedEmptySettlements int
}

// ChainFlow is a missing finalized on-chain deposit or withdrawal discovered
// during chain history reconciliation.
type ChainFlow struct {
	Kind               FlowKind  `json:"kind"`
	Source             string    `json:"source"`
	Signature          string    `json:"signature"`
	Slot               uint64    `json:"slot"`
	ConfirmedAt        time.Time `json:"confirmed_at"`
	TargetReserve      string    `json:"target_reserve"`
	Market             *string   `json:"market,omitempty"`
	LiquidityMint      string    `json:"liquidity_mint"`
	AmountRaw          int64     `json:"amount_raw"`
	Mode               string    `json:"mode,omitempty"`
	AssignedPositionID int64     `json:"assigned_position_id,omitempty"`
	PrincipalDeltaRaw  int64     `json:"principal_delta_raw,omitempty"`
	PostHoldingRaw     int64     `json:"post_holding_raw,omitempty"`
	HoldingDeltaRaw    int64     `json:"holding_delta_raw,omitempty"`
}

// AmbiguousTx records a finalized transaction involving both the vault and a
// non-zero wallet stablecoin delta that could not be unambiguously classified.
type AmbiguousTx struct {
	Signature    string           `json:"signature"`
	Slot         uint64           `json:"slot"`
	Reason       string           `json:"reason"`
	WalletDeltas map[string]int64 `json:"wallet_deltas,omitempty"`
	Programs     []string         `json:"programs,omitempty"`
}

// PositionRepair captures the per-position principal delta for an active position.
type PositionRepair struct {
	PositionID             int64  `json:"position_id"`
	Status                 string `json:"status"`
	StoredPrincipalRaw     int64  `json:"stored_principal_raw"`
	PreReplayPrincipalRaw  int64  `json:"pre_replay_principal_raw"`
	PostReplayPrincipalRaw int64  `json:"post_replay_principal_raw"`
	LastHoldingSlot        int64  `json:"last_holding_slot"`
}

// UnanchoredCleanupPlan records recorded DB rows proven on-chain to never touch
// the vault, settings, obligations, or idle ATAs (or to have failed on-chain).
type UnanchoredCleanupPlan struct {
	DepositIDs         []int64  `json:"deposit_ids,omitempty"`
	WithdrawalIDs      []int64  `json:"withdrawal_ids,omitempty"`
	HoldingEventIDs    []int64  `json:"holding_event_ids,omitempty"`
	VerifiedSignatures []string `json:"verified_signatures,omitempty"`
}

// SplitConsolidationPlan merges duplicate active user_yield_positions rows for
// a single Squads vault into the earliest canonical active position.
type SplitConsolidationPlan struct {
	KeepPositionID       int64   `json:"keep_position_id"`
	DropPositionIDs      []int64 `json:"drop_position_ids"`
	DemoteInitHoldingIDs []int64 `json:"demote_init_holding_ids,omitempty"`
	ReassignHoldingCount int     `json:"reassign_holding_count"`
}

// AuditResult is the full reconciliation outcome for one vault.
type AuditResult struct {
	Scope                    VaultScope              `json:"scope"`
	Status                   Status                  `json:"status"`
	Reasons                  []string                `json:"reasons,omitempty"`
	StoredActivePrincipalRaw int64                   `json:"stored_active_principal_raw"`
	PreReplayPrincipalRaw    int64                   `json:"pre_replay_principal_raw"`
	PostReplayPrincipalRaw   int64                   `json:"post_replay_principal_raw"`
	StoredPositionCurrentRaw int64                   `json:"stored_position_current_raw"`
	LiveOnChainValueRaw      *int64                  `json:"live_onchain_value_raw,omitempty"`
	LiveOnChainSlot          uint64                  `json:"live_onchain_slot,omitempty"`
	HasPositionHistory       bool                    `json:"has_position_history"`
	RecordedDeposits         int                     `json:"recorded_deposits"`
	RecordedWithdrawals      int                     `json:"recorded_withdrawals"`
	ScannedSignatures        int                     `json:"scanned_signatures"`
	FetchedTransactions      int                     `json:"fetched_transactions"`
	MissingFlows             []ChainFlow             `json:"missing_flows,omitempty"`
	AmbiguousTxs             []AmbiguousTx           `json:"ambiguous_txs,omitempty"`
	UnanchoredRecordedSigs   []string                `json:"unanchored_recorded_sigs,omitempty"`
	UnanchoredCleanup        *UnanchoredCleanupPlan  `json:"unanchored_cleanup,omitempty"`
	SplitConsolidation       *SplitConsolidationPlan `json:"split_consolidation,omitempty"`
	PositionRepairs          []PositionRepair        `json:"position_repairs,omitempty"`
	Applied                  bool                    `json:"applied,omitempty"`
	ApplyError               string                  `json:"apply_error,omitempty"`
}

// Report aggregates audit and optional apply results across a cohort of vaults.
type Report struct {
	Mode                    string         `json:"mode"`
	GeneratedAt             time.Time      `json:"generated_at"`
	CutoffUTC               string         `json:"cutoff_utc"`
	MinExcessRaw            int64          `json:"min_excess_raw"`
	PostToleranceRaw        int64          `json:"post_tolerance_raw"`
	TotalVaults             int            `json:"total_vaults"`
	CleanRepair             int            `json:"clean_repair"`
	CleanUnanchoredCleanup  int            `json:"clean_unanchored_cleanup"`
	CleanSplitConsolidation int            `json:"clean_split_consolidation"`
	AlreadyClean            int            `json:"already_clean"`
	NeedsReview             int            `json:"needs_review"`
	Applied                 int            `json:"applied"`
	ApplyFailed             int            `json:"apply_failed"`
	TotalExcessBefore       int64          `json:"total_excess_before_raw"`
	TotalExcessAfter        int64          `json:"total_excess_after_raw"`
	ReasonCounts            map[string]int `json:"reason_counts,omitempty"`
	Results                 []AuditResult  `json:"results"`
}
