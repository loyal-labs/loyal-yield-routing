package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnreconcile"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "loyal-earn-reconcile: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		mode             = flag.String("mode", "audit", "execution mode: audit (read-only) or apply (atomic per-vault writes)")
		walletFlag       = flag.String("wallet", "", "comma-separated wallet address(es) to reconcile")
		allDrifted       = flag.Bool("all-drifted", false, "scan all pre-observer drifted active retail Earn vaults")
		cutoffUTC        = flag.String("cutoff", earnreconcile.PreObserverCutoffUTC, "pre-observer position created_at cutoff (RFC3339)")
		minExcessRaw     = flag.Int64("min-excess-raw", earnreconcile.DefaultMinExcessRaw, "minimum principal excess in micro-USD units")
		postToleranceRaw = flag.Int64("post-tolerance-raw", earnreconcile.DefaultPostToleranceRaw, "allowed post-repair principal above live value in micro-USD units")
		limit            = flag.Int("limit", 0, "optional cap on vaults audited (0 = all)")
		concurrency      = flag.Int("concurrency", 2, "max concurrent RPC vault audits")
		rpcRPS           = flag.Float64("rpc-rps", 20, "shared RPC request rate limit (calls/sec)")
		alwaysScan       = flag.Bool("always-scan", false, "always scan full chain history even when live value covers principal")
		planCleanup      = flag.Bool("plan-cleanup", false, "verify unanchored DB rows on-chain and plan multi-active-position consolidations")
		applyUnanchored  = flag.Bool("apply-unanchored", false, "in apply mode, delete proven-unanchored DB rows and re-replay principal")
		applySplits      = flag.Bool("apply-splits", false, "in apply mode, consolidate duplicate active split positions into the earliest canonical row")
		databaseURL      = flag.String("database-url", "", "Postgres DSN (defaults to DATABASE_URL or NEON_DATABASE_URL)")
		rpcURL           = flag.String("rpc-url", "", "Solana JSON-RPC URL (defaults to SOLANA_RPC_URL or HELIUS_RPC_URL)")
		outPath          = flag.String("out", "", "optional path to write full JSON report")
		quiet            = flag.Bool("quiet", false, "suppress per-vault progress lines")
	)
	flag.Parse()

	var wallets []string
	if strings.TrimSpace(*walletFlag) != "" {
		for _, part := range strings.Split(*walletFlag, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				wallets = append(wallets, trimmed)
			}
		}
	}
	if len(wallets) == 0 && !*allDrifted {
		return fmt.Errorf("specify --wallet=<address> or --all-drifted")
	}

	dsn := firstNonEmpty(*databaseURL, os.Getenv("DATABASE_URL"), os.Getenv("NEON_DATABASE_URL"))
	if dsn == "" {
		return fmt.Errorf("missing database URL (--database-url, DATABASE_URL, or NEON_DATABASE_URL)")
	}
	rpcEndpoint := firstNonEmpty(*rpcURL, os.Getenv("SOLANA_RPC_URL"), os.Getenv("HELIUS_RPC_URL"))
	if rpcEndpoint == "" {
		return fmt.Errorf("missing Solana RPC URL (--rpc-url, SOLANA_RPC_URL, or HELIUS_RPC_URL)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, dsn, int32(max(*concurrency+2, 4)))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()

	client, err := chain.New(rpcEndpoint, 30*time.Second)
	if err != nil {
		return fmt.Errorf("create chain client: %w", err)
	}

	reconciler := earnreconcile.NewReconciler(pool, earnreconcile.NewRPCScannerWithRPS(client, *rpcRPS))
	report, err := reconciler.Run(ctx, earnreconcile.Options{
		Mode:             *mode,
		Wallets:          wallets,
		CutoffUTC:        *cutoffUTC,
		MinExcessRaw:     *minExcessRaw,
		PostToleranceRaw: *postToleranceRaw,
		Limit:            *limit,
		Concurrency:      *concurrency,
		AlwaysScanChain:  *alwaysScan,
		PlanCleanup:      *planCleanup,
		ApplyUnanchored:  *applyUnanchored,
		ApplySplits:      *applySplits,
		Progress: func(done, total int, res earnreconcile.AuditResult) {
			if *quiet {
				return
			}
			live := "n/a"
			if res.LiveOnChainValueRaw != nil {
				live = formatUSD(*res.LiveOnChainValueRaw)
			}
			reasons := ""
			if len(res.Reasons) > 0 {
				reasons = " reasons=" + strings.Join(res.Reasons, ",")
			}
			fmt.Fprintf(os.Stderr, "[%d/%d] %-13s wallet=%s stored=%s post=%s live=%s missing=%d ambig=%d%s\n",
				done, total, res.Status, shortKey(res.Scope.WalletAddress),
				formatUSD(res.StoredActivePrincipalRaw), formatUSD(res.PostReplayPrincipalRaw), live,
				len(res.MissingFlows), len(res.AmbiguousTxs), reasons)
		},
	})
	if err != nil {
		return err
	}

	if *outPath != "" {
		encoded, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal report: %w", err)
		}
		if err := os.WriteFile(*outPath, append(encoded, '\n'), 0o600); err != nil {
			return fmt.Errorf("write report %s: %w", *outPath, err)
		}
	}

	printSummary(report)
	if report.ApplyFailed > 0 {
		return fmt.Errorf("%d vault repair(s) failed during apply", report.ApplyFailed)
	}
	return nil
}

func printSummary(r earnreconcile.Report) {
	fmt.Printf("mode=%s vaults=%d clean_repair=%d clean_unanchored=%d clean_split=%d already_clean=%d needs_review=%d applied=%d apply_failed=%d\n",
		r.Mode, r.TotalVaults, r.CleanRepair, r.CleanUnanchoredCleanup, r.CleanSplitConsolidation, r.AlreadyClean, r.NeedsReview, r.Applied, r.ApplyFailed)
	fmt.Printf("excess_before=%s excess_after=%s\n",
		formatUSD(r.TotalExcessBefore), formatUSD(r.TotalExcessAfter))
	if len(r.ReasonCounts) > 0 {
		fmt.Println("reasons:")
		for reason, count := range r.ReasonCounts {
			fmt.Printf("  %-40s %d\n", reason, count)
		}
	}
	for _, res := range r.Results {
		isClean := res.Status == earnreconcile.StatusCleanRepair ||
			res.Status == earnreconcile.StatusCleanUnanchoredCleanup ||
			res.Status == earnreconcile.StatusCleanSplitConsolidation
		if len(r.Results) <= 20 || isClean || res.ApplyError != "" {
			live := "n/a"
			if res.LiveOnChainValueRaw != nil {
				live = formatUSD(*res.LiveOnChainValueRaw)
			}
			fmt.Printf("  %-25s wallet=%s vault=%s stored=%s -> post=%s (live=%s) missing=%d applied=%v",
				res.Status, shortKey(res.Scope.WalletAddress), shortKey(res.Scope.VaultPubkey),
				formatUSD(res.StoredActivePrincipalRaw), formatUSD(res.PostReplayPrincipalRaw),
				live, len(res.MissingFlows), res.Applied)
			if len(res.Reasons) > 0 {
				fmt.Printf(" reasons=[%s]", strings.Join(res.Reasons, ", "))
			}
			if res.ApplyError != "" {
				fmt.Printf(" apply_err=%q", res.ApplyError)
			}
			fmt.Println()
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func shortKey(k string) string {
	if len(k) <= 10 {
		return k
	}
	return k[:8]
}

func formatUSD(raw int64) string {
	return fmt.Sprintf("$%.2f", float64(raw)/1_000_000.0)
}
