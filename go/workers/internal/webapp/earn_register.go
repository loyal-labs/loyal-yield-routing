package webapp

import (
	"context"
	"log/slog"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
)

type earnFamily struct {
	name        string
	appGrants   []Grant
	yieldGrants []Grant
	ready       func(earnRoutes) bool
	register    func(earnRoutes, huma.API)
}

var earnFamilies = []earnFamily{
	earnStateFamily,
	earnEarningsFamily,
	earnTransactionsFamily,
	earnPublicFamily,
	earnObservabilityFamily,
	earnSessionFamily,
	earnPrivyFamily,
	earnWalletAuthFamily,
	earnAuthSessionFamily,
	earnDepositFamily,
	earnWithdrawFamily,
	earnAutodepositFamily,
	earnRefundsFamily,
	earnWprepFamily,
	earnDprepFamily,
	earnEvmDepositFamily,
	earnTronDepositFamily,
	earnBridgeFamily,
	earnReferralsFamily,
	earnLaunchFamily,
	earnMixpanelCohortFamily,
	earnSweepNotifyFamily,
	earnOverviewFamily,
	earnDeskEarningsFamily,
	earnDeskHoldingsFamily,
	earnLegacyStateFamily,
	earnLegacyTransactionsFamily,
}

func registerEarn(api huma.API, h earnRoutes) {
	for _, family := range earnFamilies {
		if h.Granted[family.name] && family.ready(h) {
			family.register(h, api)
		}
	}
}

func documentEarn(api huma.API) {
	for _, family := range earnFamilies {
		family.register(earnRoutes{}, api)
	}
}

var referralEarningsGrants = []Grant{
	TableGrant("loyal_yield.referral_earn_max_program", "SELECT"),
	TableGrant("loyal_yield.referral_earn_max_capital_status", "SELECT"),
	TableGrant("loyal_yield.referral_earn_max_capital_resets", "SELECT"),
	TableGrant("loyal_yield.referral_attribution_conflicts", "SELECT"),
	TableGrant("loyal_yield.referral_earn_max_paid", "SELECT"),
}

type earnGrantSpec struct {
	name        string
	appGrants   []Grant
	yieldGrants []Grant
}

func earnGrantSpecs() []earnGrantSpec {
	specs := make([]earnGrantSpec, 0, len(earnFamilies)+1)
	for _, family := range earnFamilies {
		specs = append(specs, earnGrantSpec{
			name:        family.name,
			appGrants:   family.appGrants,
			yieldGrants: family.yieldGrants,
		})
	}
	// Invite links and signups also work before the rewards migrations are installed.
	specs = append(specs, earnGrantSpec{
		name:        referralEarningsGrant,
		yieldGrants: referralEarningsGrants,
	})
	return specs
}

func CheckEarnGrants(ctx context.Context, appDB, yieldDB *pgxpool.Pool) map[string]bool {
	return EarnGrantsMap(CheckEarnGrantStatuses(ctx, appDB, yieldDB))
}

func CheckEarnGrantStatuses(ctx context.Context, appDB, yieldDB *pgxpool.Pool) map[string]GrantStatus {
	return checkEarnGrantStatusesWith(ctx, appDB, yieldDB, true, CheckGrantStatus)
}

func checkEarnGrantStatusesWith(
	ctx context.Context,
	appDB, yieldDB *pgxpool.Pool,
	warnUnconfigured bool,
	check func(context.Context, *pgxpool.Pool, string, []Grant) GrantStatus,
) map[string]GrantStatus {
	specs := earnGrantSpecs()
	statuses := make(map[string]GrantStatus, len(specs))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, spec := range specs {
		wg.Go(func() {
			status := familyGrantStatus(ctx, spec, appDB, yieldDB, warnUnconfigured, check)
			mu.Lock()
			statuses[spec.name] = status
			mu.Unlock()
		})
	}
	wg.Wait()
	return statuses
}

func ProbePendingEarnGrants(ctx context.Context, appDB, yieldDB *pgxpool.Pool, statuses map[string]GrantStatus) (gained bool, pending int) {
	return probePendingEarnGrantsWith(ctx, appDB, yieldDB, statuses, ProbeGrantStatus)
}

func probePendingEarnGrantsWith(
	ctx context.Context,
	appDB, yieldDB *pgxpool.Pool,
	statuses map[string]GrantStatus,
	check func(context.Context, *pgxpool.Pool, string, []Grant) GrantStatus,
) (gained bool, pending int) {
	var toProbe []earnGrantSpec
	for _, spec := range earnGrantSpecs() {
		if statuses[spec.name] == GrantError {
			toProbe = append(toProbe, spec)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, spec := range toProbe {
		wg.Go(func() {
			next := familyGrantStatus(ctx, spec, appDB, yieldDB, false, check)
			mu.Lock()
			statuses[spec.name] = next
			if next == GrantHeld {
				gained = true
			}
			if next == GrantError {
				pending++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	return gained, pending
}

func PendingEarnGrants(statuses map[string]GrantStatus) int {
	n := 0
	for _, status := range statuses {
		if status == GrantError {
			n++
		}
	}
	return n
}

func EarnGrantsMap(statuses map[string]GrantStatus) map[string]bool {
	granted := make(map[string]bool, len(statuses))
	for name, status := range statuses {
		granted[name] = status == GrantHeld
	}
	return granted
}

func familyGrantStatus(
	ctx context.Context,
	spec earnGrantSpec,
	appDB, yieldDB *pgxpool.Pool,
	warnUnconfigured bool,
	check func(context.Context, *pgxpool.Pool, string, []Grant) GrantStatus,
) GrantStatus {
	appStatus := singlePoolGrantStatus(ctx, spec.name, appDB, spec.appGrants, warnUnconfigured, check)
	if appStatus == GrantDenied {
		return GrantDenied
	}
	yieldStatus := singlePoolGrantStatus(ctx, spec.name, yieldDB, spec.yieldGrants, warnUnconfigured, check)
	if yieldStatus == GrantDenied {
		return GrantDenied
	}
	if appStatus == GrantError || yieldStatus == GrantError {
		return GrantError
	}
	return GrantHeld
}

func singlePoolGrantStatus(
	ctx context.Context,
	family string,
	pool *pgxpool.Pool,
	want []Grant,
	warnUnconfigured bool,
	check func(context.Context, *pgxpool.Pool, string, []Grant) GrantStatus,
) GrantStatus {
	if len(want) == 0 {
		return GrantHeld
	}
	if pool == nil {
		if warnUnconfigured {
			slog.Warn(family+" not served by Go: its database is not configured", "grants", want)
		}
		return GrantDenied
	}
	return check(ctx, pool, family, want)
}
