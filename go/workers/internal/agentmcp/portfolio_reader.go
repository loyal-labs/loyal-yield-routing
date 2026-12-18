package agentmcp

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
	"golang.org/x/sync/errgroup"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earncatalog"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

var (
	mainnetUSDCMint = solana.MustPublicKeyFromBase58(earncatalog.USDC)
	tokenProgramID  = solana.TokenProgramID
	token2022ID     = solana.Token2022ProgramID
	stablecoinMints = map[solana.PublicKey]bool{
		solana.MustPublicKeyFromBase58(earncatalog.USDC):  true,
		solana.MustPublicKeyFromBase58(earncatalog.USDT):  true,
		solana.MustPublicKeyFromBase58(earncatalog.USDS):  true,
		solana.MustPublicKeyFromBase58(earncatalog.PYUSD): true,
		solana.MustPublicKeyFromBase58(earncatalog.USDG):  true,
		solana.MustPublicKeyFromBase58(earncatalog.CASH):  true,
	}
)

type VaultBalanceSummary struct {
	VaultIndex   int      `json:"vaultIndex"`
	Name         string   `json:"name"`
	Address      string   `json:"address,omitempty"`
	UsdcBalance  float64  `json:"usdcBalance"`
	DeployedUsdc *float64 `json:"deployedUsdc,omitempty"`
	IdleUsdc     *float64 `json:"idleUsdc,omitempty"`
	SolBalance   *float64 `json:"solBalance,omitempty"`
	ApyPct       *float64 `json:"apyPct,omitempty"`
	EarnedUsd    *float64 `json:"earnedUsd,omitempty"`
	Status       string   `json:"status"`
	PendingNote  string   `json:"pendingNote,omitempty"`
}

type PendingOperationSummary struct {
	RequestID string `json:"requestId"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	AmountRaw string `json:"amountRaw,omitempty"`
	ReadyBy   string `json:"readyBy,omitempty"`
	CanClaim  bool   `json:"canClaim,omitempty"`
}

type AccountOverview struct {
	WalletAddress       string                    `json:"walletAddress"`
	SettingsPDA         string                    `json:"settingsPda"`
	TotalUsdcEquivalent float64                   `json:"totalUsdcEquivalent"`
	IdleCashUsdc        float64                   `json:"idleCashUsdc"`
	Vaults              []VaultBalanceSummary     `json:"vaults"`
	PendingOperations   []PendingOperationSummary `json:"pendingOperations"`
	FetchedAt           string                    `json:"fetchedAt"`
	Warnings            []string                  `json:"warnings,omitempty"`
}

type HistoryEntry struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"` // earn_max | agent | earn
	Title     string   `json:"title"`
	Detail    string   `json:"detail,omitempty"`
	AmountUsd *float64 `json:"amountUsd,omitempty"`
	Status    string   `json:"status"`
	Signature string   `json:"signature,omitempty"`
	Timestamp string   `json:"timestamp"`
}

type AccountHistory struct {
	Period        string         `json:"period"`
	Kind          string         `json:"kind"`
	EarnMaxEarned *float64       `json:"earnMaxEarnedUsd,omitempty"`
	Entries       []HistoryEntry `json:"entries"`
	FetchedAt     string         `json:"fetchedAt"`
}

type RequestStatusView struct {
	RequestID string         `json:"requestId"`
	Kind      string         `json:"kind"`
	Status    string         `json:"status"`
	Found     bool           `json:"found"`
	CanClaim  bool           `json:"canClaim,omitempty"`
	ReadyBy   string         `json:"readyBy,omitempty"`
	AmountRaw string         `json:"amountRaw,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
	CheckedAt string         `json:"checkedAt"`
}

type PortfolioReader interface {
	AccountOverview(ctx context.Context, wallet, settingsPDA string) (AccountOverview, error)
	History(ctx context.Context, wallet, settingsPDA, period, kind string, limit int) (AccountHistory, error)
	RequestStatus(ctx context.Context, wallet, settingsPDA, requestID string) (RequestStatusView, error)
}

// LivePortfolioReader wires Loyal's existing chain.Client, yield DB (Earn),
// and earnmax.Reader alongside the agent audit store to answer MCP read tools
// with live data.
type LivePortfolioReader struct {
	Chain   *chain.Client
	YieldDB *pgxpool.Pool
	EarnMax *earnmax.Reader
	Store   Store
	Now     func() time.Time
}

type earnVaultDBSummary struct {
	DeployedRaw  uint64
	PrincipalRaw uint64
	HasPosition  bool
	ApyPct       *float64
}

func (r *LivePortfolioReader) nowUTC() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *LivePortfolioReader) readVaultStablecoinsRaw(ctx context.Context, owner solana.PublicKey) (uint64, error) {
	if r.Chain == nil {
		return 0, nil
	}
	var totalRaw uint64
	for _, prog := range []solana.PublicKey{tokenProgramID, token2022ID} {
		_, accounts, err := r.Chain.TokenAccounts(ctx, owner, prog, rpc.CommitmentConfirmed, 0)
		if err != nil {
			continue
		}
		for i := range accounts {
			ta, decErr := spl.DecodeTokenAccount(&accounts[i])
			if decErr != nil {
				continue
			}
			if stablecoinMints[ta.Mint] {
				totalRaw += ta.Amount
			}
		}
	}
	return totalRaw, nil
}

func (r *LivePortfolioReader) readVaultSOL(ctx context.Context, owner solana.PublicKey) *float64 {
	if r.Chain == nil {
		return nil
	}
	_, accounts, err := r.Chain.Accounts(ctx, []solana.PublicKey{owner}, rpc.CommitmentConfirmed, 0)
	if err != nil || len(accounts) == 0 || accounts[0] == nil {
		return nil
	}
	solVal := math.Round(float64(accounts[0].Lamports)/1e5) / 1e4
	return &solVal
}

func (r *LivePortfolioReader) readEarnVaultSummary(ctx context.Context, settingsPDA string) (earnVaultDBSummary, error) {
	var out earnVaultDBSummary
	if r.YieldDB == nil {
		return out, nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	tx, err := r.YieldDB.BeginTx(qCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(qCtx) }()
	if _, err := tx.Exec(qCtx, "SET LOCAL statement_timeout = 5000"); err != nil {
		return out, err
	}

	var vaultID int64
	err = tx.QueryRow(qCtx, `
		SELECT id
		FROM loyal_yield.managed_vaults
		WHERE active = TRUE AND settings = $1 AND vault_index = 1
		ORDER BY last_seen_at DESC, id DESC
		LIMIT 1
	`, settingsPDA).Scan(&vaultID)
	if err == nil {
		var reserveSum int64
		if sumErr := tx.QueryRow(qCtx, `
			SELECT COALESCE(SUM(amount_raw), 0)
			FROM loyal_yield.vault_reserve_positions_current
			WHERE vault_id = $1
			  AND amount_raw > 0
			  AND COALESCE(planning_metadata->>'amountSemantics', planning_metadata->>'amount_semantics', '') IN (
			    'kamino_redeemable_liquidity',
			    'redeemable_liquidity_amount'
			  )
		`, vaultID).Scan(&reserveSum); sumErr == nil && reserveSum > 0 {
			out.DeployedRaw = uint64(reserveSum)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	var currentRaw, principalRaw int64
	err = tx.QueryRow(qCtx, `
		SELECT current_amount_raw, principal_amount_raw
		FROM loyal_yield.user_yield_positions
		WHERE settings = $1 AND vault_index = 1 AND status = 'active'
		ORDER BY updated_at DESC, id DESC
		LIMIT 1
	`, settingsPDA).Scan(&currentRaw, &principalRaw)
	if err == nil {
		out.HasPosition = true
		if principalRaw > 0 {
			out.PrincipalRaw = uint64(principalRaw)
		}
		if out.DeployedRaw == 0 && currentRaw > 0 {
			out.DeployedRaw = uint64(currentRaw)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}

	var apyBps int64
	if err := tx.QueryRow(qCtx, `
		SELECT loyal_apy_bps
		FROM loyal_yield.earn_apy_hourly_snapshots
		ORDER BY sample_hour DESC, id DESC
		LIMIT 1
	`).Scan(&apyBps); err == nil && apyBps > 0 {
		pct := math.Round(float64(apyBps)) / 100
		out.ApyPct = &pct
	}

	if err := tx.Commit(qCtx); err != nil {
		return out, err
	}
	return out, nil
}

func (r *LivePortfolioReader) AccountOverview(ctx context.Context, wallet, settingsPDA string) (AccountOverview, error) {
	now := r.nowUTC()
	out := AccountOverview{
		WalletAddress:     wallet,
		SettingsPDA:       settingsPDA,
		Vaults:            make([]VaultBalanceSummary, 0, 3),
		PendingOperations: make([]PendingOperationSummary, 0),
		FetchedAt:         now.Format(time.RFC3339),
	}

	settingsKey, err := solana.PublicKeyFromBase58(strings.TrimSpace(settingsPDA))
	if err != nil {
		out.Warnings = append(out.Warnings, "Smart account settings PDA is not yet provisioned for this wallet.")
		return out, nil
	}

	vault0Addr, _, err0 := squads.SmartAccountAddress(settingsKey, 0)
	vault1Addr, _, err1 := squads.SmartAccountAddress(settingsKey, 1)
	vault2Addr, _, err2 := squads.SmartAccountAddress(settingsKey, earnmax.AccountIndex)

	var (
		v0StableRaw uint64
		v0SOL       *float64
		v1IdleRaw   uint64
		earnSummary earnVaultDBSummary
		earnDBErr   error
		emSummary   *earnmax.Summary
		emErr       error
	)

	g, gCtx := errgroup.WithContext(ctx)
	if r.Chain != nil && err0 == nil {
		g.Go(func() error {
			if raw, err := r.readVaultStablecoinsRaw(gCtx, vault0Addr); err == nil {
				v0StableRaw = raw
			}
			v0SOL = r.readVaultSOL(gCtx, vault0Addr)
			return nil
		})
	}
	if r.Chain != nil && err1 == nil {
		g.Go(func() error {
			if raw, err := r.readVaultStablecoinsRaw(gCtx, vault1Addr); err == nil {
				v1IdleRaw = raw
			}
			return nil
		})
	}
	if r.YieldDB != nil && err1 == nil {
		g.Go(func() error {
			sum, err := r.readEarnVaultSummary(gCtx, settingsKey.String())
			if err != nil {
				earnDBErr = err
				return nil
			}
			earnSummary = sum
			return nil
		})
	}
	if r.EarnMax != nil && err2 == nil {
		g.Go(func() error {
			summary, err := r.EarnMax.Summary(gCtx, settingsKey)
			if err != nil {
				emErr = err
				return nil
			}
			emSummary = &summary
			return nil
		})
	}
	_ = g.Wait()

	v0USDC := math.Round(float64(v0StableRaw)/1e4) / 100
	v1IdleUSDC := math.Round(float64(v1IdleRaw)/1e4) / 100
	v1DeployedUSDC := math.Round(float64(earnSummary.DeployedRaw)/1e4) / 100
	v1TotalRaw := earnSummary.DeployedRaw + v1IdleRaw
	v1TotalUSDC := math.Round(float64(v1TotalRaw)/1e4) / 100

	v0 := VaultBalanceSummary{
		VaultIndex:  0,
		Name:        "Cash",
		Address:     vault0Addr.String(),
		UsdcBalance: v0USDC,
		SolBalance:  v0SOL,
		Status:      "active",
	}
	v1 := VaultBalanceSummary{
		VaultIndex:   1,
		Name:         "Earn",
		Address:      vault1Addr.String(),
		UsdcBalance:  v1TotalUSDC,
		DeployedUsdc: &v1DeployedUSDC,
		IdleUsdc:     &v1IdleUSDC,
		ApyPct:       earnSummary.ApyPct,
		Status:       "active",
	}
	if earnSummary.HasPosition && earnSummary.PrincipalRaw > 0 && v1TotalRaw > earnSummary.PrincipalRaw {
		earned := math.Round(float64(v1TotalRaw-earnSummary.PrincipalRaw)/1e4) / 100
		v1.EarnedUsd = &earned
	}
	if earnSummary.DeployedRaw > 0 {
		v1.PendingNote = fmt.Sprintf("$%.2f deployed in Kamino lending · $%.2f idle in vault", v1DeployedUSDC, v1IdleUSDC)
	}
	if earnDBErr != nil {
		out.Warnings = append(out.Warnings, "Earn deployed Kamino position lookup temporarily unavailable; Earn balance reflects idle vault tokens only.")
	}

	v2 := VaultBalanceSummary{
		VaultIndex: 2,
		Name:       "Earn MAX",
		Address:    vault2Addr.String(),
		Status:     "unavailable",
	}

	if emSummary != nil {
		v2.UsdcBalance = math.Round(emSummary.BalanceUsd*100) / 100
		v2.EarnedUsd = emSummary.EarnedUsd
		v2.Status = emSummary.Goal
		if emSummary.CurrentApyBps != nil {
			pct := float64(*emSummary.CurrentApyBps) / 100
			v2.ApyPct = &pct
		} else if emSummary.ForecastApyBps != nil {
			pct := float64(*emSummary.ForecastApyBps) / 100
			v2.ApyPct = &pct
		}
		if emSummary.Withdrawal != nil {
			v2.PendingNote = fmt.Sprintf("Withdrawal %s (ready by %s)", emSummary.Withdrawal.Status, emSummary.Withdrawal.ReadyBy)
			out.PendingOperations = append(out.PendingOperations, PendingOperationSummary{
				RequestID: emSummary.Withdrawal.RequestID,
				Kind:      "earn_max_withdrawal",
				Status:    emSummary.Withdrawal.Status,
				AmountRaw: emSummary.Withdrawal.AmountRaw,
				ReadyBy:   emSummary.Withdrawal.ReadyBy,
				CanClaim:  emSummary.Withdrawal.CanClaim,
			})
		}
	} else if emErr != nil {
		out.Warnings = append(out.Warnings, "Earn MAX live summary temporarily unavailable.")
	}

	out.Vaults = []VaultBalanceSummary{v0, v1, v2}
	out.IdleCashUsdc = v0.UsdcBalance
	out.TotalUsdcEquivalent = math.Round((v0.UsdcBalance+v1.UsdcBalance+v2.UsdcBalance)*100) / 100
	return out, nil
}

func (r *LivePortfolioReader) History(ctx context.Context, wallet, settingsPDA, period, kind string, limit int) (AccountHistory, error) {
	if period == "" {
		period = "30d"
	}
	if kind == "" {
		kind = "all"
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	out := AccountHistory{
		Period:    period,
		Kind:      kind,
		Entries:   make([]HistoryEntry, 0, limit),
		FetchedAt: r.nowUTC().Format(time.RFC3339),
	}

	if (kind == "all" || kind == "earn_max") && r.EarnMax != nil {
		if settingsKey, err := solana.PublicKeyFromBase58(strings.TrimSpace(settingsPDA)); err == nil {
			if act, err := r.EarnMax.Activity(ctx, settingsKey); err == nil {
				if act.Earnings != nil {
					var val float64
					switch period {
					case "7d":
						days := act.Earnings.Days
						if len(days) > 7 {
							days = days[len(days)-7:]
						}
						for _, d := range days {
							val += d.NetEarnedUsd
						}
					case "30d":
						days := act.Earnings.Days
						if len(days) > 30 {
							days = days[len(days)-30:]
						}
						for _, d := range days {
							val += d.NetEarnedUsd
						}
					default:
						val = act.Earnings.NetEarnedUsd
					}
					val = math.Round(val*100) / 100
					out.EarnMaxEarned = &val
				}
				for _, op := range act.Operations {
					if len(out.Entries) >= limit {
						break
					}
					out.Entries = append(out.Entries, HistoryEntry{
						ID:        op.ID,
						Kind:      "earn_max",
						Title:     "Earn MAX " + op.Action,
						Status:    op.Status,
						Signature: op.Signature,
						Timestamp: op.Timestamp,
					})
				}
			}
		}
	}

	if (kind == "all" || kind == "agent") && r.Store != nil {
		if events, err := r.Store.ListAuditEventsByWallet(ctx, wallet, limit); err == nil {
			for _, ev := range events {
				if len(out.Entries) >= limit {
					break
				}
				title := ev.EventKind
				if ev.ToolName != "" {
					title = "Tool: " + ev.ToolName
				}
				out.Entries = append(out.Entries, HistoryEntry{
					ID:        ev.ID,
					Kind:      "agent",
					Title:     title,
					Detail:    ev.Assistant,
					Status:    ev.Outcome,
					Timestamp: ev.CreatedAt.UTC().Format(time.RFC3339),
				})
			}
		}
	}
	return out, nil
}

func (r *LivePortfolioReader) RequestStatus(ctx context.Context, wallet, settingsPDA, requestID string) (RequestStatusView, error) {
	now := r.nowUTC()
	out := RequestStatusView{
		RequestID: requestID,
		Found:     false,
		Status:    "not_found",
		CheckedAt: now.Format(time.RFC3339),
	}
	if r.EarnMax != nil {
		if settingsKey, err := solana.PublicKeyFromBase58(strings.TrimSpace(settingsPDA)); err == nil {
			if summary, err := r.EarnMax.Summary(ctx, settingsKey); err == nil && summary.Withdrawal != nil {
				if summary.Withdrawal.RequestID == requestID {
					out.Found = true
					out.Kind = "earn_max_withdrawal"
					out.Status = summary.Withdrawal.Status
					out.CanClaim = summary.Withdrawal.CanClaim
					out.ReadyBy = summary.Withdrawal.ReadyBy
					out.AmountRaw = summary.Withdrawal.AmountRaw
					return out, nil
				}
			}
		}
	}
	if r.Store != nil {
		if events, err := r.Store.ListAuditEventsByWallet(ctx, wallet, 50); err == nil {
			for _, ev := range events {
				if ev.ID == requestID {
					out.Found = true
					out.Kind = ev.EventKind
					out.Status = ev.Outcome
					out.Detail = ev.Detail
					return out, nil
				}
			}
		}
	}
	return out, nil
}
