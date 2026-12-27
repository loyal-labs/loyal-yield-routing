package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/referral"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
)

const cronUsage = "usage: loyal-web cron smart-account-reconcile | earn-yield-joy [--dry-run] | earn-events-mixpanel [--dry-run] | earn-max-referral-facts [referee-app-user-id] [--dry-run] | earn-max-referral-fees [--anchor] [--dry-run] | push-list [--dry-run] [--limit n] <file>"

// runCron runs one of the jobs vercel.json used to schedule and prints the
// summary the Next route answered with. A job that cannot start, or that is
// refused the lock, exits non-zero so the timer's unit shows failed.
func runCron(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "push-list" {
		return runPushList(ctx, args[1:])
	}
	anchor := false
	if len(args) > 1 && args[0] == "earn-max-referral-fees" && args[1] == "--anchor" {
		anchor = true
		args = append([]string{args[0]}, args[2:]...)
	}
	var referee string
	if len(args) > 1 && args[0] == "earn-max-referral-facts" && args[1] != "--dry-run" {
		if len(args) > 3 || (len(args) == 3 && args[2] != "--dry-run") {
			return errors.New(cronUsage)
		}
		referee = args[1]
		args = append([]string{args[0]}, args[2:]...)
	}
	dryRun := len(args) == 2 && args[1] == "--dry-run"
	if len(args) == 0 || (len(args) == 2 && !dryRun) || len(args) > 2 || (dryRun && args[0] != "earn-yield-joy" && args[0] != "earn-events-mixpanel" && args[0] != "earn-max-referral-facts" && args[0] != "earn-max-referral-fees") {
		return errors.New(cronUsage)
	}
	appDB := openDB(ctx, "cron", "WEB_APP_DATABASE_URL")
	if appDB == nil {
		return errors.New("cron needs WEB_APP_DATABASE_URL")
	}
	defer appDB.Close()
	yieldDB := openDB(ctx, "cron", "WEB_YIELD_DATABASE_URL")
	if yieldDB != nil {
		defer yieldDB.Close()
	}
	timescaleDB := openDB(ctx, "cron", "TIMESCALEDB_URL")
	if timescaleDB != nil {
		defer timescaleDB.Close()
	}
	var rpcClient *chain.Client
	if endpoint, err := engine.OptionalCredential("WEB_SOLANA_RPC_URL"); err != nil {
		return err
	} else if endpoint != "" {
		if rpcClient, err = chain.New(endpoint, 10*time.Second); err != nil {
			return errors.New("WEB_SOLANA_RPC_URL is not a usable RPC URL")
		}
	}
	if args[0] == "earn-max-referral-fees" {
		if rpcClient == nil || yieldDB == nil {
			return errors.New("earn-max-referral-fees requires a Solana RPC and Yield database")
		}
		report, err := referral.NewStore(yieldDB, appDB, nil).CollectFees(ctx, rpcClient, anchor, dryRun)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return err
		}
		if report.Status == "held" {
			return errors.New("Earn Max referral fee evidence is held")
		}
		return nil
	}
	if args[0] == "earn-max-referral-facts" {
		if rpcClient == nil || yieldDB == nil {
			return errors.New("earn-max-referral-facts needs WEB_SOLANA_RPC_URL and WEB_YIELD_DATABASE_URL")
		}
		store := referral.NewStore(yieldDB, appDB, nil)
		var summary any
		var err error
		if referee == "" {
			summary, err = store.CollectCapitalBatch(ctx, rpcClient, dryRun)
		} else {
			summary, err = store.CollectCapital(ctx, rpcClient, referee, dryRun)
		}
		if encodeErr := json.NewEncoder(os.Stdout).Encode(summary); encodeErr != nil && err == nil {
			return encodeErr
		}
		if err != nil {
			return fmt.Errorf("cron earn-max-referral-facts: %w", err)
		}
		return nil
	}
	webEarn := earn(ctx, prometheus.NewRegistry(), rpcClient, appDB, yieldDB, timescaleDB)
	if webEarn == nil {
		return errors.New("cron needs a valid LOYAL_WEB_SOLANA_CLUSTER")
	}
	if push := newWalletPush(appDB); push != nil {
		webEarn.CampaignPush = push
		enableEarnPush(webEarn, push)
	}
	crons := webapp.NewCrons(appDB, *webEarn)
	if token, ok := optionalCredential("earnings analytics", "MIXPANEL_PROJECT_TOKEN"); token != "" {
		crons.Mixpanel = webapp.NewMixpanelTracker(token)
	} else if ok {
		degraded("earnings analytics", errors.New("MIXPANEL_PROJECT_TOKEN is not installed"))
	}
	var summary any
	var err error
	switch args[0] {
	case "smart-account-reconcile":
		summary, err = crons.SmartAccountReconcile(ctx)
	case "earn-yield-joy":
		if yieldDB == nil || timescaleDB == nil {
			return errors.New("earn-yield-joy needs WEB_YIELD_DATABASE_URL and TIMESCALEDB_URL")
		}
		if rpcClient == nil {
			return errors.New("earn-yield-joy needs WEB_SOLANA_RPC_URL for Earn MAX")
		}
		crons.EarnMax = earnmax.NewReader(rpcClient, yieldDB)
		summary, err = crons.EarnYieldJoy(ctx, dryRun)
	case "earn-events-mixpanel":
		if yieldDB == nil || crons.Mixpanel == nil {
			return errors.New("earn-events-mixpanel needs WEB_YIELD_DATABASE_URL and MIXPANEL_PROJECT_TOKEN")
		}
		summary, err = crons.EarnEventsMixpanel(ctx, dryRun)
	default:
		return errors.New(cronUsage)
	}
	if encodeErr := json.NewEncoder(os.Stdout).Encode(summary); encodeErr != nil && err == nil {
		err = encodeErr
	}
	if err != nil {
		return fmt.Errorf("cron %s: %w", args[0], err)
	}
	return nil
}

// runPushList is started by hand, never by a timer.
func runPushList(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("push-list", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dryRun := flags.Bool("dry-run", false, "")
	limit := flags.Int("limit", 0, "")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 || *limit < 0 {
		return errors.New(cronUsage)
	}
	raw, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return errors.New("push-list cannot read its file")
	}
	appDB, yieldDB := openDB(ctx, "cron", "WEB_APP_DATABASE_URL"), openDB(ctx, "cron", "WEB_YIELD_DATABASE_URL")
	if appDB != nil {
		defer appDB.Close()
	}
	if yieldDB != nil {
		defer yieldDB.Close()
	}
	endpoint, err := engine.OptionalCredential("WEB_SOLANA_RPC_URL")
	if err != nil {
		return err
	}
	if appDB == nil || yieldDB == nil || endpoint == "" {
		return errors.New("push-list needs WEB_APP_DATABASE_URL, WEB_YIELD_DATABASE_URL and WEB_SOLANA_RPC_URL")
	}
	rpcClient, err := chain.New(endpoint, 10*time.Second)
	if err != nil {
		return errors.New("WEB_SOLANA_RPC_URL is not a usable RPC URL")
	}
	webEarn := earn(ctx, prometheus.NewRegistry(), rpcClient, appDB, yieldDB, nil)
	if webEarn == nil {
		return errors.New("cron needs a valid LOYAL_WEB_SOLANA_CLUSTER")
	}
	webEarn.CampaignPush = newWalletPush(appDB)
	list, err := webapp.ParsePushList(raw, webEarn.Cluster.Loyal())
	if err != nil {
		return err
	}
	summary, err := webapp.NewCrons(appDB, *webEarn).PushList(ctx, list, *limit, *dryRun)
	if encodeErr := json.NewEncoder(os.Stdout).Encode(summary); encodeErr != nil && err == nil {
		err = encodeErr
	}
	if err != nil {
		return fmt.Errorf("cron push-list: %w", err)
	}
	return nil
}
