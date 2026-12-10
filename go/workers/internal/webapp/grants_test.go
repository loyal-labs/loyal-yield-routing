package webapp

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func closedPortPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	pool, err := pgxpool.New(t.Context(), fmt.Sprintf("postgres://u:p@%s/db?sslmode=disable", addr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestCheckAndProbeGrantStatusReturnErrorOnConnectionRefused(t *testing.T) {
	pool := closedPortPool(t)
	oldDelay := grantRetryDelay
	grantRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { grantRetryDelay = oldDelay })

	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
	defer cancel()
	if got := CheckGrantStatus(ctx, pool, "earn stats", StatsGrants); got != GrantError {
		t.Fatalf("CheckGrantStatus on closed port = %v, want GrantError", got)
	}
	if got := ProbeGrantStatus(t.Context(), pool, "earn stats", StatsGrants); got != GrantError {
		t.Fatalf("ProbeGrantStatus on closed port = %v, want GrantError", got)
	}
}

func TestProbePendingEarnGrantsRecoversOnlyErroredFamilies(t *testing.T) {
	pool := closedPortPool(t)
	var calls atomic.Int32
	statuses := checkEarnGrantStatusesWith(t.Context(), pool, pool, false, func(_ context.Context, _ *pgxpool.Pool, family string, _ []Grant) GrantStatus {
		switch family {
		case earnPublicFamily.name:
			return GrantError
		case earnReferralsFamily.name:
			return GrantError
		case earnDepositFamily.name:
			return GrantDenied
		default:
			return GrantHeld
		}
	})
	if pending := PendingEarnGrants(statuses); pending != 2 {
		t.Fatalf("initial PendingEarnGrants = %d, want 2", pending)
	}
	if granted := EarnGrantsMap(statuses); granted[earnPublicFamily.name] || granted[earnDepositFamily.name] || !granted[earnStateFamily.name] {
		t.Fatalf("unexpected initial EarnGrantsMap: public=%v deposit=%v state=%v",
			granted[earnPublicFamily.name], granted[earnDepositFamily.name], granted[earnStateFamily.name])
	}

	gained, pending := probePendingEarnGrantsWith(t.Context(), pool, pool, statuses, func(_ context.Context, _ *pgxpool.Pool, family string, _ []Grant) GrantStatus {
		calls.Add(1)
		switch family {
		case earnPublicFamily.name:
			return GrantHeld
		case earnReferralsFamily.name:
			return GrantDenied
		default:
			t.Errorf("unexpected re-probe of resolved family %q", family)
			return GrantHeld
		}
	})
	if !gained || pending != 0 {
		t.Fatalf("probePendingEarnGrantsWith = (gained=%v, pending=%d), want (true, 0)", gained, pending)
	}
	if calls.Load() == 0 {
		t.Fatal("expected pending families to be probed")
	}
	if statuses[earnPublicFamily.name] != GrantHeld || statuses[earnReferralsFamily.name] != GrantDenied || statuses[earnDepositFamily.name] != GrantDenied {
		t.Fatalf("unexpected statuses after probe: public=%v referrals=%v deposit=%v",
			statuses[earnPublicFamily.name], statuses[earnReferralsFamily.name], statuses[earnDepositFamily.name])
	}
}
