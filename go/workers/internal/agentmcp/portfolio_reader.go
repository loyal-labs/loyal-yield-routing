package agentmcp

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
	"golang.org/x/sync/errgroup"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

var (
	mainnetUSDCMint = solana.MustPublicKeyFromBase58("EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v")
	tokenProgramID  = solana.TokenProgramID
	token2022ID     = solana.Token2022ProgramID
)

type VaultBalanceSummary struct {
	VaultIndex   int      `json:"vaultIndex"`
	Name         string   `json:"name"`
	Address      string   `json:"address,omitempty"`
	UsdcBalance  float64  `json:"usdcBalance"`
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
	WalletAddress        string                    `json:"walletAddress"`
	SettingsPDA          string                    `json:"settingsPda"`
	TotalUsdcEquivalent  float64                   `json:"totalUsdcEquivalent"`
	IdleCashUsdc         float64                   `json:"idleCashUsdc"`
	Vaults               []VaultBalanceSummary     `json:"vaults"`
	PendingOperations    []PendingOperationSummary `json:"pendingOperations"`
	FetchedAt            string                    `json:"fetchedAt"`
	Warnings             []string                  `json:"warnings,omitempty"`
}

type HistoryEntry struct {
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // earn_max | agent | earn
	Title       string  `json:"title"`
	Detail      string  `json:"detail,omitempty"`
	AmountUsd   *float64 `json:"amountUsd,omitempty"`
	Status      string  `json:"status"`
	Signature   string  `json:"signature,omitempty"`
	Timestamp   string  `json:"timestamp"`
}

type AccountHistory struct {
	Period          string         `json:"period"`
	Kind            string         `json:"kind"`
	EarnMaxEarned   *float64       `json:"earnMaxEarnedUsd,omitempty"`
	Entries         []HistoryEntry `json:"entries"`
	FetchedAt       string         `json:"fetchedAt"`
}

type RequestStatusView struct {
	RequestID   string         `json:"requestId"`
	Kind        string         `json:"kind"`
	Status      string         `json:"status"`
	Found       bool           `json:"found"`
	CanClaim    bool           `json:"canClaim,omitempty"`
	ReadyBy     string         `json:"readyBy,omitempty"`
	AmountRaw   string         `json:"amountRaw,omitempty"`
	Detail      map[string]any `json:"detail,omitempty"`
	CheckedAt   string         `json:"checkedAt"`
}

type PortfolioReader interface {
	AccountOverview(ctx context.Context, wallet, settingsPDA string) (AccountOverview, error)
	History(ctx context.Context, wallet, settingsPDA, period, kind string, limit int) (AccountHistory, error)
	RequestStatus(ctx context.Context, wallet, settingsPDA, requestID string) (RequestStatusView, error)
}

// LivePortfolioReader wires Loyal's existing chain.Client and earnmax.Reader
// alongside the agent audit store to answer MCP read tools with live data.
type LivePortfolioReader struct {
	Chain   *chain.Client
	EarnMax *earnmax.Reader
	Store   Store
	Now     func() time.Time
}

func (r *LivePortfolioReader) nowUTC() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

func (r *LivePortfolioReader) readVaultUSDC(ctx context.Context, owner solana.PublicKey) (float64, error) {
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
			if ta.Mint == mainnetUSDCMint {
				totalRaw += ta.Amount
			}
		}
	}
	return math.Round(float64(totalRaw)/1e4) / 100, nil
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
		v0USDC     float64
		v1IdleUSDC float64
		emSummary  *earnmax.Summary
		emErr      error
	)

	g, gCtx := errgroup.WithContext(ctx)
	if r.Chain != nil && err0 == nil {
		g.Go(func() error {
			val, err := r.readVaultUSDC(gCtx, vault0Addr)
			if err == nil {
				v0USDC = val
			}
			return nil
		})
	}
	if r.Chain != nil && err1 == nil {
		g.Go(func() error {
			val, err := r.readVaultUSDC(gCtx, vault1Addr)
			if err == nil {
				v1IdleUSDC = val
			}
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

	v0 := VaultBalanceSummary{
		VaultIndex:  0,
		Name:        "Cash",
		Address:     vault0Addr.String(),
		UsdcBalance: v0USDC,
		Status:      "active",
	}
	v1 := VaultBalanceSummary{
		VaultIndex:  1,
		Name:        "Earn",
		Address:     vault1Addr.String(),
		UsdcBalance: v1IdleUSDC,
		Status:      "active",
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
