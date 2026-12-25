// loyal-policy-closeout closes our records of Earn and Autodeposit policies
// that were removed on chain while the observer did not notice. It only lists
// them unless -mode=apply is given, and it can be run again at any time.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/earn"
)

const mainnetGenesisHash = "5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "loyal-policy-closeout: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "audit", "audit (read-only) or apply (one transaction per policy)")
	flag.Parse()
	if *mode != "audit" && *mode != "apply" {
		return fmt.Errorf("unknown mode %q", *mode)
	}
	dsn := cmp.Or(os.Getenv("DATABASE_URL"), os.Getenv("NEON_DATABASE_URL"))
	endpoint := cmp.Or(os.Getenv("SOLANA_RPC_URL"), os.Getenv("HELIUS_RPC_URL"))
	if dsn == "" || endpoint == "" {
		return errors.New("set DATABASE_URL and SOLANA_RPC_URL")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	client, err := chain.New(endpoint, 30*time.Second)
	if err != nil {
		return err
	}
	genesis, err := client.GenesisHash(ctx)
	if err != nil {
		return err
	}
	if genesis.String() != mainnetGenesisHash {
		return errors.New("the RPC endpoint is not mainnet")
	}
	pool, err := db.Open(ctx, dsn, 2)
	if err != nil {
		return err
	}
	defer pool.Close()

	store := earn.NewStore(pool)
	removed, checked, err := store.RemovedPolicies(ctx, client)
	if err != nil {
		return err
	}
	closed, review := 0, 0
	for _, policy := range removed {
		action := "stale"
		switch {
		case policy.RunsVault:
			action = "needs review: an active vault runs on it"
			review++
		case *mode == "apply":
			if err := store.RecordPolicyRemoval(ctx, policy.PolicyRemovalInput); err != nil {
				return fmt.Errorf("close %s after %d others: %w", policy.PolicyAccount, closed, err)
			}
			action = "closed"
			closed++
		}
		fmt.Printf("%s settings=%s %s\n", policy.PolicyAccount, policy.Settings, action)
	}
	fmt.Printf("mode=%s checked=%d removed_on_chain=%d closed=%d needs_review=%d\n", *mode, checked, len(removed), closed, review)
	return nil
}
