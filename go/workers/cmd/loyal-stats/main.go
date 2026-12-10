package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnstats"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/stats"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webserve"
)

//go:embed all:dist
var embedded embed.FS

func open(ctx context.Context, name string) (*pgxpool.Pool, error) {
	dsn, err := engine.Credential(name)
	if err != nil {
		return nil, err
	}
	pool, err := db.OpenLazy(ctx, dsn, 4)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return pool, nil
}

var snapshotAppGrants = []webapp.Grant{
	webapp.TableGrant("public.app_users", "SELECT"),
	webapp.TableGrant("public.loyal_stats_snapshots", "SELECT"),
	webapp.TableGrant("public.loyal_stats_snapshots", "INSERT"),
	webapp.TableGrant("public.loyal_stats_snapshots", "UPDATE"),
}

var snapshotYieldGrants = []webapp.Grant{
	webapp.TableGrant("loyal_yield.user_yield_positions", "SELECT"),
	webapp.TableGrant("loyal_yield.managed_vaults", "SELECT"),
	webapp.TableGrant("loyal_yield.route_policies", "SELECT"),
	webapp.TableGrant("loyal_yield.vault_reserve_positions_current", "SELECT"),
	webapp.TableGrant("loyal_yield.vault_idle_token_balances_current", "SELECT"),
	webapp.TableGrant("loyal_yield.user_yield_position_holding_events", "SELECT"),
	webapp.TableGrant("loyal_yield.rebalance_decisions", "SELECT"),
	webapp.TableGrant("loyal_yield.balance_sweep_policies", "SELECT"),
	webapp.TableGrant("loyal_yield.balance_sweep_targets", "SELECT"),
}

var (
	snapshotGrantRetryInitial = 250 * time.Millisecond
	snapshotGrantRetryCap     = 15 * time.Second
)

func waitSnapshotGrants(
	ctx context.Context,
	check func(context.Context, string, *pgxpool.Pool, []webapp.Grant) ([]webapp.Grant, error),
	cfg stats.Config,
) bool {
	checks := []struct {
		name   string
		pool   *pgxpool.Pool
		grants []webapp.Grant
	}{{"App", cfg.App, snapshotAppGrants}, {"Yield", cfg.Yield, snapshotYieldGrants}}

	waited := false
	lastErr := ""
	for delay := snapshotGrantRetryInitial; ; delay = min(2*delay, snapshotGrantRetryCap) {
		var retryErr error
		var retryDB string
		for _, c := range checks {
			missing, err := check(ctx, c.name, c.pool, c.grants)
			if err != nil {
				retryErr = err
				retryDB = c.name
				break
			}
			if len(missing) > 0 {
				slog.Warn("stats snapshot writer disabled", "database", c.name, "missing", missing)
				return false
			}
		}
		if retryErr == nil {
			if waited {
				slog.Info("stats snapshot writer enabled")
			}
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if msg := retryDB + ":" + retryErr.Error(); msg != lastErr {
			slog.Warn("stats snapshot writer waiting for database grants", "database", retryDB, "error", retryErr)
			lastErr = msg
		}
		waited = true
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
	}
}

func run(ctx context.Context) error {
	cfg := stats.Config{Addr: os.Getenv("LOYAL_STATS_ADDRESS"), Release: webserve.Release()}
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:10082"
	}
	var err error
	if cfg.Dist, err = fs.Sub(embedded, "dist"); err != nil {
		return err
	}
	if cfg.App, err = open(ctx, "STATS_APP_DATABASE_URL"); err != nil {
		return err
	}
	defer cfg.App.Close()
	if cfg.Yield, err = open(ctx, "STATS_YIELD_DATABASE_URL"); err != nil {
		return err
	}
	defer cfg.Yield.Close()
	slackURL, err := engine.OptionalCredential("STATS_SLACK_WEBHOOK_URL")
	if err != nil {
		return err
	}
	var writing sync.WaitGroup
	defer writing.Wait()
	writerCtx, stopWriter := context.WithCancel(ctx)
	defer stopWriter()
	writing.Go(func() {
		if !waitSnapshotGrants(writerCtx, func(ctx context.Context, _ string, pool *pgxpool.Pool, grants []webapp.Grant) ([]webapp.Grant, error) {
			return webapp.MissingGrants(ctx, pool, grants)
		}, cfg) {
			return
		}
		earnstats.NewRefresher(cfg.App, cfg.Yield, slackURL).Run(writerCtx)
	})
	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           stats.New(cfg),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	slog.Info("loyal-stats listening", "address", cfg.Addr, "release", cfg.Release)
	select {
	case err := <-failed:
		stopWriter()
		return err
	case <-ctx.Done():
	}
	stopWriter()
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: loyal-stats")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("loyal-stats stopped", "error", err)
		os.Exit(1)
	}
}
