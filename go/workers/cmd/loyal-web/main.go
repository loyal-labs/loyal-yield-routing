package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/bridge"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/email"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/releasecontrol"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webserve"
)

//go:embed all:dist
var embedded embed.FS

var appEnvironment = "prod"

func config() (webapp.Config, error) {
	cfg := webapp.Config{
		Addr:        envOr("LOYAL_WEB_ADDRESS", "127.0.0.1:8080"),
		AppHost:     os.Getenv("LOYAL_WEB_APP_HOST"),
		Release:     webserve.Release(),
		Environment: appEnvironment,
	}
	var err error
	if cfg.Dist, err = fs.Sub(embedded, "dist"); err != nil {
		return cfg, err
	}
	cfg.Dist = webserve.WithAssetFallback(cfg.Dist, os.DirFS("/opt/loyal/assets/web"))
	if cfg.Upstream, err = parseOrigin("LOYAL_WEB_UPSTREAM", "https://app.askloyal.com"); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func parseOrigin(name, fallback string) (*url.URL, error) {
	origin, err := url.Parse(envOr(name, fallback))
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return nil, fmt.Errorf("%s: want an origin like https://host", name)
	}
	return origin, nil
}

func degraded(routes string, err error) {
	slog.Warn(routes+" not served by Go", "reason", err.Error())
}

func optionalCredential(routes, name string) (string, bool) {
	value, err := engine.OptionalCredential(name)
	if err != nil {
		degraded(routes, err)
		return "", false
	}
	return value, true
}

func openDB(ctx context.Context, routes, credential string) *pgxpool.Pool {
	dsn, ok := optionalCredential(routes, credential)
	if !ok || dsn == "" {
		return nil
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		degraded(routes, fmt.Errorf("invalid %s credential", credential))
		return nil
	}
	poolConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		degraded(routes, fmt.Errorf("cannot open the %s pool", credential))
		return nil
	}
	return pool
}

func openAuth(appDB *pgxpool.Pool, sessionGranted bool) (*webapp.Auth, *chain.Client) {
	auth, rpcClient, err := buildAuth(appDB, sessionGranted)
	if err != nil {
		degraded("session routes", err)
		return nil, nil
	}
	return auth, rpcClient
}

func buildAuth(appDB *pgxpool.Pool, sessionGranted bool) (*webapp.Auth, *chain.Client, error) {
	secret, err := engine.OptionalCredential("AUTH_JWT_SECRET")
	if err != nil {
		return nil, nil, err
	}
	publicKey, err := engine.OptionalCredential("AUTH_JWT_RS256_PUBLIC_KEY")
	if err != nil {
		return nil, nil, err
	}
	if secret == "" && publicKey == "" {
		return nil, nil, nil
	}
	endpoint, err := engine.OptionalCredential("WEB_SOLANA_RPC_URL")
	if err != nil {
		return nil, nil, err
	}
	if appDB == nil || endpoint == "" {
		return nil, nil, errors.New("needs WEB_APP_DATABASE_URL and WEB_SOLANA_RPC_URL")
	}
	if !sessionGranted {
		return nil, nil, errors.New("web app role lacks the session grants")
	}
	rpcClient, err := chain.New(endpoint, 10*time.Second)
	if err != nil {
		return nil, nil, errors.New("WEB_SOLANA_RPC_URL is not a usable RPC URL")
	}
	auth, err := webapp.NewAuth(secret, publicKey, appDB, rpcClient)
	return auth, rpcClient, err
}

type grantVerdicts struct{ Content, Stats, Session, EarnMax, AgentBeta, AgentAuth, Push, Yield, WithdrawalConsent, WithdrawalAttempt, WithdrawalStatus, ReleaseControl bool }

type grantStates struct{ Content, Stats, Session, EarnMax, AgentBeta, AgentAuth, Push, Yield, WithdrawalConsent, WithdrawalAttempt, WithdrawalStatus, ReleaseControl webapp.GrantStatus }

type grantCheckEntry struct {
	status *webapp.GrantStatus
	pool   *pgxpool.Pool
	routes string
	grants []webapp.Grant
}

func (s *grantStates) entries(appDB, yieldDB *pgxpool.Pool) []grantCheckEntry {
	return []grantCheckEntry{
		{&s.Content, appDB, "content reads", webapp.ContentGrants},
		{&s.Stats, appDB, "earn stats", webapp.StatsGrants},
		{&s.Session, appDB, "session routes", webapp.AuthGrants},
		{&s.EarnMax, appDB, "Earn MAX routes", webapp.EarnMaxGrants},
		{&s.AgentBeta, appDB, "Agent beta invite routes", webapp.AgentBetaGrants},
		{&s.AgentAuth, appDB, "Agent auth and grant routes", webapp.AgentAuthGrants},
		{&s.Push, appDB, "push tokens", webapp.PushGrants},
		{&s.Yield, yieldDB, "Earn MAX route state", webapp.YieldGrants},
		{&s.WithdrawalConsent, yieldDB, "Earn MAX withdrawal consent", webapp.WithdrawalConsentGrants},
		{&s.WithdrawalAttempt, yieldDB, "Earn MAX withdrawal claim accounting", webapp.WithdrawalAttemptGrants},
		{&s.WithdrawalStatus, yieldDB, "Earn MAX withdrawal cost status", webapp.WithdrawalStatusGrants},
		{&s.ReleaseControl, yieldDB, "Earn MAX release controls and deposit quotes", webapp.ReleaseControlGrants},
	}
}

func (s grantStates) verdicts() grantVerdicts {
	return grantVerdicts{
		Content:           s.Content == webapp.GrantHeld,
		Stats:             s.Stats == webapp.GrantHeld,
		Session:           s.Session == webapp.GrantHeld,
		EarnMax:           s.EarnMax == webapp.GrantHeld,
		AgentBeta:         s.AgentBeta == webapp.GrantHeld,
		AgentAuth:         s.AgentAuth == webapp.GrantHeld,
		Push:              s.Push == webapp.GrantHeld,
		Yield:             s.Yield == webapp.GrantHeld,
		WithdrawalConsent: s.WithdrawalConsent == webapp.GrantHeld,
		WithdrawalAttempt: s.WithdrawalAttempt == webapp.GrantHeld,
		WithdrawalStatus:  s.WithdrawalStatus == webapp.GrantHeld,
		ReleaseControl:    s.ReleaseControl == webapp.GrantHeld,
	}
}

func (s grantStates) pending() int {
	n := 0
	for _, status := range []webapp.GrantStatus{
		s.Content, s.Stats, s.Session, s.EarnMax, s.AgentBeta, s.AgentAuth, s.Push,
		s.Yield, s.WithdrawalConsent, s.WithdrawalAttempt, s.WithdrawalStatus, s.ReleaseControl,
	} {
		if status == webapp.GrantError {
			n++
		}
	}
	return n
}

func checkGrantStates(ctx context.Context, appDB, yieldDB *pgxpool.Pool) grantStates {
	ctx, cancel := context.WithTimeout(ctx, grantBound)
	defer cancel()
	var s grantStates
	var wg sync.WaitGroup
	for _, c := range s.entries(appDB, yieldDB) {
		if c.pool != nil {
			wg.Go(func() { *c.status = webapp.CheckGrantStatus(ctx, c.pool, c.routes, c.grants) })
		}
	}
	wg.Wait()
	return s
}

func checkGrants(ctx context.Context, appDB, yieldDB *pgxpool.Pool) grantVerdicts {
	return checkGrantStates(ctx, appDB, yieldDB).verdicts()
}

func probePendingGrantStates(
	ctx context.Context,
	appDB, yieldDB *pgxpool.Pool,
	states *grantStates,
	probe func(context.Context, *pgxpool.Pool, string, []webapp.Grant) webapp.GrantStatus,
) (gained bool, pending int) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range states.entries(appDB, yieldDB) {
		if c.pool == nil || *c.status != webapp.GrantError {
			continue
		}
		wg.Go(func() {
			next := probe(ctx, c.pool, c.routes, c.grants)
			mu.Lock()
			*c.status = next
			if next == webapp.GrantHeld {
				gained = true
			}
			if next == webapp.GrantError {
				pending++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	return gained, pending
}

func earnMax(rpcClient *chain.Client, grants grantVerdicts, yieldDB *pgxpool.Pool) *webapp.EarnMax {
	const routes = "Earn MAX routes"
	cluster, err := webapp.ParseSolanaCluster(os.Getenv("LOYAL_WEB_SOLANA_CLUSTER"))
	if err != nil {
		degraded(routes, err)
		return nil
	}
	if !grants.EarnMax {
		return nil
	}
	var invites webapp.InviteCodes
	if hashes, ok := optionalCredential("Earn MAX invite redemption", "EARN_MAX_INVITE_CODE_HASHES"); ok {
		if invites, err = webapp.ParseInviteCodes(hashes); err != nil {
			degraded("Earn MAX invite redemption", err)
		}
	}
	var yield earnmax.Querier
	if yieldDB != nil && grants.Yield {
		yield = yieldDB
	}
	var consents *earnmax.WithdrawalConsentStore
	if yieldDB != nil && grants.WithdrawalConsent {
		consents = earnmax.NewWithdrawalConsentStore(yieldDB)
	}
	var attempts webapp.WithdrawalClaimAttempts
	if consents != nil && grants.WithdrawalAttempt {
		attempts = earnmax.NewWithdrawalAttemptStore(yieldDB, rpcClient)
	}
	var withdrawalStatus *earnmax.WithdrawalCostStatusReader
	if consents != nil && grants.WithdrawalStatus {
		withdrawalStatus = earnmax.NewWithdrawalCostStatusReader(yieldDB)
	}
	var deposits *earnmax.DepositQuoter
	var releases releasecontrol.Querier
	if yieldDB != nil && grants.ReleaseControl {
		deposits = earnmax.NewDepositQuoter(yieldDB, rpcClient)
		releases = yieldDB
	}
	return &webapp.EarnMax{Reader: earnmax.NewReader(rpcClient, yield), Consents: consents, Attempts: attempts, WithdrawalStatus: withdrawalStatus, Deposits: deposits, Releases: releases, Cluster: cluster, Invites: invites}
}

func newEarnTemplate(refusals *webapp.SponsorRefusals, yieldDB, timescaleDB *pgxpool.Pool) *webapp.Earn {
	cluster, err := webapp.ParseSolanaCluster(os.Getenv("LOYAL_WEB_SOLANA_CLUSTER"))
	if err != nil {
		degraded("Earn routes", err)
		return nil
	}
	e := &webapp.Earn{YieldDB: yieldDB, Cluster: cluster, Timescale: timescaleDB, Relay: bridge.NewRelay(), Refusals: refusals, TestWallets: webapp.TestWalletsFromEnv()}
	if raw, ok := optionalCredential("Relay swap quotes", "WEB_EVM_RPC_URLS"); ok {
		if e.Relay.EVMRPC, err = bridge.ParseEVMRPCURLs(raw); err != nil {
			degraded("Relay swap quotes", fmt.Errorf("WEB_EVM_RPC_URLS: %w", err))
		}
	}
	if raw, ok := optionalCredential("Earn transaction routes", "EARN_YIELD_ROUTER_PUBLIC_KEY"); ok && raw != "" {
		if e.PolicySigner, err = earnprep.ParsePolicySigner(raw); err != nil {
			if errors.Is(err, earnprep.ErrCompromisedPolicySigner) {
				e.CompromisedPolicySigner = true
			}
			degraded("Earn transaction routes", err)
		}
	}
	secret, okSecret := optionalCredential("Earn session mint", "AUTH_JWT_SECRET")
	private, okPrivate := optionalCredential("Earn session mint", "AUTH_JWT_RS256_PRIVATE_KEY")
	if okSecret && okPrivate {
		if e.Session, err = jwt.NewSigner(secret, strings.ReplaceAll(private, `\n`, "\n")); err != nil {
			degraded("Earn session mint", fmt.Errorf("AUTH_JWT_RS256_PRIVATE_KEY: %w", err))
		}
	}
	if raw, ok := optionalCredential("Earn realtime token", "REALTIME_AUTH_SECRET"); ok && raw != "" {
		if e.Realtime, err = jwt.NewRealtimeIssuer(raw); err != nil {
			degraded("Earn realtime token", err)
		}
		e.RealtimeURL = webapp.ResolveRealtimeEventsURL(appEnvironment)
	}
	if raw, ok := optionalCredential("sponsored smart account setup", "SMART_ACCOUNT_SPONSOR_PK"); ok {
		if e.Sponsor, err = earnprep.NewSponsor(raw); err != nil {
			degraded("sponsored smart account setup", err)
		}
	}
	endpoint, okEndpoint := optionalCredential("observability ingest", "OBSERVABILITY_OTLP_ENDPOINT")
	key, okKey := optionalCredential("observability ingest", "OBSERVABILITY_INGESTION_API_KEY")
	if okEndpoint && okKey && endpoint != "" && key != "" {
		if u, err := url.Parse(strings.TrimSpace(endpoint)); err == nil && u.Host != "" {
			e.OTLP = &webapp.OTLP{Endpoint: u, IngestionKey: strings.TrimSpace(key)}
		} else {
			degraded("observability ingest", errors.New("OBSERVABILITY_OTLP_ENDPOINT is not a URL"))
		}
	}
	appID, okID := optionalCredential("Privy sign-in", "PRIVY_APP_ID")
	appSecret, okAppSecret := optionalCredential("Privy sign-in", "PRIVY_APP_SECRET")
	if okID && okAppSecret && appID != "" && appSecret != "" {
		domains := webapp.ParseCookieParentDomains(os.Getenv("AUTH_COOKIE_PARENT_DOMAIN"))
		if len(domains) == 0 {
			degraded("Privy sign-in", errors.New("AUTH_COOKIE_PARENT_DOMAIN is not set"))
		}
		e.Privy = &webapp.Privy{AppID: strings.TrimSpace(appID), AppSecret: strings.TrimSpace(appSecret), CookieParentDomains: domains}
	}
	capSecret, okCap := optionalCredential("wallet sign-in", "CAP_SECRET")
	if okSecret && okCap && strings.TrimSpace(capSecret) != "" {
		domains := webapp.ParseCookieParentDomains(os.Getenv("AUTH_COOKIE_PARENT_DOMAIN"))
		if len(domains) == 0 {
			degraded("wallet sign-in", errors.New("AUTH_COOKIE_PARENT_DOMAIN is not set"))
		}
		if e.WalletAuth, err = webapp.NewWalletAuth(strings.TrimSpace(capSecret), strings.TrimSpace(secret), strings.TrimSpace(os.Getenv("AUTH_APP_NAME")), domains); err != nil {
			degraded("wallet sign-in", err)
		}
	}
	if key, ok := optionalCredential("Relay keyed quotes", "RELAY_API_KEY"); ok && key != "" {
		e.Relay.APIKey = strings.TrimSpace(key)
	}
	if recipient, err := bridge.ParseRecipient(bridge.AddressEVM, strings.TrimSpace(os.Getenv("RELAY_APP_FEE_RECIPIENT"))); err != nil {
		slog.Warn("bridge out quotes answer 503 until the recipient is set", "reason", fmt.Sprintf("RELAY_APP_FEE_RECIPIENT: %v", err))
	} else {
		e.Relay.AppFeeRecipient = recipient
	}
	if timescaleDB == nil {
		degraded(timescaleRoutes, errors.New("no TIMESCALEDB_URL pool"))
	}
	e.MixpanelCohortSecret, _ = optionalCredential("Mixpanel cohort push", "MIXPANEL_COHORT_WEBHOOK_SECRET")
	e.SweepNotifySecret, _ = optionalCredential("sweep notify push", "SOLANA_WEEK_NOTIFY_SECRET")
	return e
}

func earn(ctx context.Context, registry *prometheus.Registry, rpcClient *chain.Client, appDB, yieldDB, timescaleDB *pgxpool.Pool) *webapp.Earn {
	e := newEarnTemplate(webapp.NewSponsorRefusals(registry), yieldDB, timescaleDB)
	if e == nil {
		return nil
	}
	e.Chain = rpcClient
	grantCtx, cancel := context.WithTimeout(ctx, grantBound)
	defer cancel()
	e.Granted = webapp.CheckEarnGrants(grantCtx, appDB, yieldDB)
	return e
}

func newWalletPush(appDB *pgxpool.Pool) *webapp.WalletPush {
	if appDB == nil {
		degraded("wallet push", errors.New("WEB_APP_DATABASE_URL is not installed, so push subscriptions cannot be read"))
		return nil
	}
	appID, _ := optionalCredential("wallet push", "ONESIGNAL_APP_ID")
	apiKey, _ := optionalCredential("wallet push", "ONESIGNAL_REST_API_KEY")
	if appID == "" || apiKey == "" {
		degraded("wallet push", errors.New("ONESIGNAL_APP_ID and ONESIGNAL_REST_API_KEY are not both installed"))
		return nil
	}
	secret, _ := optionalCredential("wallet push route", "PUSH_DEBUG_SECRET")
	if secret == "" {
		degraded("wallet push route", errors.New("PUSH_DEBUG_SECRET is not installed"))
	}
	return webapp.NewWalletPush(appDB, webapp.OneSignalConfig{
		AppID:             appID,
		RESTAPIKey:        apiKey,
		EarningsChannelID: os.Getenv("ONESIGNAL_EARNINGS_CHANNEL_ID"),
		AlertsChannelID:   os.Getenv("ONESIGNAL_ALERTS_CHANNEL_ID"),
	}, secret)
}

func enableEarnPush(e *webapp.Earn, push *webapp.WalletPush) {
	if os.Getenv("LOYAL_AUTODEPOSIT_PUSH") == "on" {
		e.Push = push
	} else {
		slog.Warn("autodeposit wallet push off", "reason", "LOYAL_AUTODEPOSIT_PUSH is not on")
	}
}

type swapHandler struct {
	current atomic.Pointer[http.Handler]
}

func (h *swapHandler) store(next http.Handler) {
	h.current.Store(&next)
}

func (h *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*h.current.Load()).ServeHTTP(w, r)
}

func assembleWebHandler(
	base webapp.Config,
	earnBase *webapp.Earn,
	appDB, yieldDB *pgxpool.Pool,
	grants grantVerdicts,
	earnGrants map[string]bool,
) (webapp.Config, http.Handler) {
	cfg := base
	if appDB != nil {
		cfg.AppDB = appDB
		cfg.ContentDB = grants.Content
		cfg.StatsDB = grants.Stats
	}
	auth, rpcClient := openAuth(appDB, grants.Session)
	if auth != nil {
		cfg.Auth = auth
		cfg.EarnMax = earnMax(rpcClient, grants, yieldDB)
		cfg.PushDB = grants.Push
		if grants.AgentBeta {
			if mode, err := webapp.ParseAgentBetaGateMode(os.Getenv("AGENT_BETA_GATE_MODE")); err != nil {
				degraded("Agent beta invite routes", err)
			} else {
				betaStore := webapp.NewAgentBetaStore(appDB)
				resendKey, _ := engine.OptionalCredential("RESEND_API_KEY")
				appOrigin := envOr("AGENT_MCP_APP_ORIGIN", email.DefaultAppURL)
				cfg.AgentBeta = &webapp.AgentBeta{
					Store:    betaStore,
					GateMode: mode,
					Email:    email.NewResendClient(resendKey, os.Getenv("LOYAL_EMAIL_FROM")),
					AppURL:   appOrigin,
				}
				if grants.AgentAuth {
					mcpGate, _ := agentmcp.ParseGateMode(string(mode))
					var relay *bridge.Relay
					if earnBase != nil && earnBase.Relay != nil {
						relay = earnBase.Relay
					} else {
						relay = bridge.NewRelay()
					}
					jupKey, _ := engine.OptionalCredential("JUPITER_API_KEY")
					var cosigner agentmcp.CoSigner
					if pubStr := strings.TrimSpace(os.Getenv("AGENT_COSIGNER_PUBKEY")); pubStr != "" {
						if pk, pkErr := solana.PublicKeyFromBase58(pubStr); pkErr == nil {
							cosigner = agentmcp.NewReadOnlyCoSigner(pk, os.Getenv("AGENT_KMS_KEY_ID"))
						}
					}
					if svc, svcErr := agentmcp.NewService(agentmcp.Config{
						IssuerURL:   envOr("AGENT_MCP_ISSUER_URL", "https://mcp.askloyal.com"),
						ResourceURL: envOr("AGENT_MCP_RESOURCE_URL", "https://mcp.askloyal.com/mcp"),
						AppOrigin:   appOrigin,
						GateMode:    mcpGate,
						BetaChecker: agentmcp.BetaCheckerFunc(func(ctx context.Context, wallet string) (bool, error) {
							rec, err := betaStore.Status(ctx, wallet)
							if err != nil {
								return false, err
							}
							return rec.Admitted, nil
						}),
						Store:   agentmcp.NewPGStore(appDB),
						RPC:     rpcClient,
						Bridge:  relay,
						Jupiter: agentmcp.NewJupiterClient(os.Getenv("JUPITER_API_BASE_URL"), jupKey),
						Alerts: webapp.NewAgentAlertDispatcher(appDB, cfg.WalletPush, webapp.AgentEmailConfig{
							ResendAPIKey: resendKey,
							From:         os.Getenv("AGENT_ALERTS_EMAIL_FROM"),
						}),
						CoSigner: cosigner,
					}); svcErr != nil {
						degraded("Agent auth and grant routes", svcErr)
					} else {
						cfg.AgentMCP = svc
					}
				}
			}
		}
	}
	if earnBase != nil {
		cloned := *earnBase
		cloned.Chain = rpcClient
		cloned.Granted = earnGrants
		cfg.Earn = &cloned
	}
	return cfg, webapp.New(cfg)
}

func recoverGrants(
	ctx context.Context,
	states grantStates,
	earnStatuses map[string]webapp.GrantStatus,
	probeCore func(context.Context, *grantStates) (gained bool, pending int),
	probeEarn func(context.Context, map[string]webapp.GrantStatus) (gained bool, pending int),
	onRecover func(grantVerdicts, map[string]bool),
) {
	for delay := grantRecoveryInitial; ; delay = min(2*delay, grantRecoveryCap) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		var coreGained, earnGained bool
		var corePending, earnPending int
		var wg sync.WaitGroup
		wg.Go(func() { coreGained, corePending = probeCore(ctx, &states) })
		if earnStatuses != nil {
			wg.Go(func() { earnGained, earnPending = probeEarn(ctx, earnStatuses) })
		}
		wg.Wait()
		if ctx.Err() != nil {
			return
		}
		remaining := corePending + earnPending
		if coreGained || earnGained {
			onRecover(states.verdicts(), webapp.EarnGrantsMap(earnStatuses))
			slog.Info("loyal-web database grants recovered", "pending", remaining)
		}
		if remaining == 0 {
			return
		}
	}
}

func run(ctx context.Context) error {
	baseCfg, err := config()
	if err != nil {
		return err
	}
	baseCfg.CoinGeckoAPIKey, _ = optionalCredential("token detail routes", "COINGECKO_API_KEY")
	appDB := openDB(ctx, "app database routes", "WEB_APP_DATABASE_URL")
	if appDB != nil {
		defer appDB.Close()
	}
	yieldDB := openDB(ctx, "Earn MAX APY", "WEB_YIELD_DATABASE_URL")
	if yieldDB != nil {
		defer yieldDB.Close()
	}
	timescaleDB := openDB(ctx, timescaleRoutes, "TIMESCALEDB_URL")
	if timescaleDB != nil {
		defer timescaleDB.Close()
	}
	registry := prometheus.NewRegistry()
	baseCfg.WalletPush = newWalletPush(appDB)
	earnBase := newEarnTemplate(webapp.NewSponsorRefusals(registry), yieldDB, timescaleDB)
	if earnBase != nil {
		earnBase.CampaignPush = baseCfg.WalletPush
		enableEarnPush(earnBase, baseCfg.WalletPush)
	}
	var states grantStates
	var earnStatuses map[string]webapp.GrantStatus
	grantCtx, cancelGrants := context.WithTimeout(ctx, grantBound)
	var grantWG sync.WaitGroup
	grantWG.Go(func() { states = checkGrantStates(grantCtx, appDB, yieldDB) })
	if earnBase != nil {
		grantWG.Go(func() { earnStatuses = webapp.CheckEarnGrantStatuses(grantCtx, appDB, yieldDB) })
	}
	grantWG.Wait()
	cancelGrants()

	cfg, initialHandler := assembleWebHandler(baseCfg, earnBase, appDB, yieldDB, states.verdicts(), webapp.EarnGrantsMap(earnStatuses))
	handler := &swapHandler{}
	handler.store(initialHandler)

	var recovery sync.WaitGroup
	defer recovery.Wait()
	recoveryCtx, stopRecovery := context.WithCancel(ctx)
	defer stopRecovery()
	if states.pending() > 0 || webapp.PendingEarnGrants(earnStatuses) > 0 {
		recovery.Go(func() {
			recoverGrants(
				recoveryCtx,
				states,
				earnStatuses,
				func(ctx context.Context, s *grantStates) (bool, int) {
					return probePendingGrantStates(ctx, appDB, yieldDB, s, webapp.ProbeGrantStatus)
				},
				func(ctx context.Context, e map[string]webapp.GrantStatus) (bool, int) {
					return webapp.ProbePendingEarnGrants(ctx, appDB, yieldDB, e)
				},
				func(grants grantVerdicts, earnGrants map[string]bool) {
					_, next := assembleWebHandler(baseCfg, earnBase, appDB, yieldDB, grants, earnGrants)
					handler.store(next)
				},
			)
		})
	}
	if cfg.Earn != nil && cfg.Earn.OTLP != nil {
		go webapp.NewCrons(appDB, *cfg.Earn).RunTelemetryHeartbeat(ctx, cfg.Release, cfg.Environment)
	} else {
		degraded("telemetry heartbeat", errors.New("OBSERVABILITY_OTLP_ENDPOINT and OBSERVABILITY_INGESTION_API_KEY are not both installed"))
	}
	if address := os.Getenv("LOYAL_METRICS_ADDRESS"); address == "" {
		degraded("metrics", errors.New("LOYAL_METRICS_ADDRESS is not set"))
	} else {
		metrics, err := engine.ListenMetrics(address, registry)
		if err != nil {
			return err
		}
		go func() {
			if err := metrics.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("loyal-web metrics", "error", err)
			}
		}()
	}
	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      webapp.WriteTimeout,
		IdleTimeout:       2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	slog.Info("loyal-web listening", "address", cfg.Addr, "release", cfg.Release, "upstream", cfg.Upstream.String())
	select {
	case err := <-failed:
		stopRecovery()
		return err
	case <-ctx.Done():
	}
	stopRecovery()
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
	if len(os.Args) == 2 && os.Args[1] == "openapi" {
		if err := json.NewEncoder(os.Stdout).Encode(webapp.OpenAPI()); err != nil {
			slog.Error("loyal-web openapi", "error", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] != "cron" {
		fmt.Fprintln(os.Stderr, "usage: loyal-web [openapi | cron <job>]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 {
		if err := runCron(ctx, os.Args[2:]); err != nil {
			slog.Error("loyal-web cron", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(ctx); err != nil {
		slog.Error("loyal-web stopped", "error", err)
		os.Exit(1)
	}
}

var (
	grantBound           = 15 * time.Second
	grantRecoveryInitial = 2 * time.Second
	grantRecoveryCap     = 15 * time.Second
)

const timescaleRoutes = "Earn earnings, state and deposit prepare"
