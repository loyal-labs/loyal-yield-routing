package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/stats"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
)

func TestWaitSnapshotGrantsRecoversAfterTransientDBOutage(t *testing.T) {
	oldInit, oldCap := snapshotGrantRetryInitial, snapshotGrantRetryCap
	snapshotGrantRetryInitial = 5 * time.Millisecond
	snapshotGrantRetryCap = 10 * time.Millisecond
	t.Cleanup(func() {
		snapshotGrantRetryInitial = oldInit
		snapshotGrantRetryCap = oldCap
	})

	var attempts atomic.Int32
	ok := waitSnapshotGrants(t.Context(), func(_ context.Context, dbName string, _ *pgxpool.Pool, _ []webapp.Grant) ([]webapp.Grant, error) {
		if dbName == "App" && attempts.Add(1) <= 2 {
			return nil, errors.New("dial tcp 127.0.0.1:6432: connect: connection refused")
		}
		return nil, nil
	}, stats.Config{})
	if !ok {
		t.Fatal("waitSnapshotGrants returned false, want true once DB recovers")
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("App grant check attempts = %d, want 3", got)
	}
}

func TestWaitSnapshotGrantsStopsImmediatelyWhenRoleLacksGrants(t *testing.T) {
	oldInit := snapshotGrantRetryInitial
	snapshotGrantRetryInitial = 5 * time.Millisecond
	t.Cleanup(func() { snapshotGrantRetryInitial = oldInit })

	var attempts atomic.Int32
	ok := waitSnapshotGrants(t.Context(), func(_ context.Context, dbName string, _ *pgxpool.Pool, _ []webapp.Grant) ([]webapp.Grant, error) {
		attempts.Add(1)
		if dbName == "Yield" {
			return []webapp.Grant{webapp.TableGrant("loyal_yield.managed_vaults", "SELECT")}, nil
		}
		return nil, nil
	}, stats.Config{})
	if ok {
		t.Fatal("waitSnapshotGrants returned true, want false when role lacks grants")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("attempts = %d, want 2 (App then Yield, no retry)", got)
	}
}

func TestWaitSnapshotGrantsStopsOnContextCancel(t *testing.T) {
	oldInit, oldCap := snapshotGrantRetryInitial, snapshotGrantRetryCap
	snapshotGrantRetryInitial = 5 * time.Millisecond
	snapshotGrantRetryCap = 10 * time.Millisecond
	t.Cleanup(func() {
		snapshotGrantRetryInitial = oldInit
		snapshotGrantRetryCap = oldCap
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	ok := waitSnapshotGrants(ctx, func(_ context.Context, _ string, _ *pgxpool.Pool, _ []webapp.Grant) ([]webapp.Grant, error) {
		return nil, errors.New("connection refused")
	}, stats.Config{})
	if ok {
		t.Fatal("waitSnapshotGrants returned true after cancellation, want false")
	}
}
