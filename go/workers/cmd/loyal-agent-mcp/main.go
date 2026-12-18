package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentkms"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/bridge"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnmax"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webapp"
)

type hs256TokenSealer struct {
	signer *jwt.HS256
}

func newHS256TokenSealer(secret []byte) agentmcp.AccessTokenSealer {
	sum := sha256.Sum256(secret)
	return hs256TokenSealer{signer: jwt.NewHS256(sum[:])}
}

func (h hs256TokenSealer) Seal(payload []byte) string {
	return h.signer.SealHS256(payload)
}

func (h hs256TokenSealer) Verify(raw, audience string, now time.Time) ([]byte, error) {
	return h.signer.Keys().Verify(raw, jwt.Audience(audience), now)
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func openPool(ctx context.Context, credName string, maxConns int32) *pgxpool.Pool {
	dsn, err := engine.OptionalCredential(credName)
	if err != nil || strings.TrimSpace(dsn) == "" {
		return nil
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		slog.Warn("invalid database credential", "credential", credName)
		return nil
	}
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		slog.Warn("failed to open database pool", "credential", credName, "error", err)
		return nil
	}
	return pool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := envOr("LOYAL_AGENT_MCP_ADDRESS", "127.0.0.1:10085")
	metricsAddr := envOr("LOYAL_METRICS_ADDRESS", "127.0.0.1:9109")
	issuerURL := envOr("AGENT_MCP_ISSUER_URL", "https://mcp.askloyal.com")
	resourceURL := envOr("AGENT_MCP_RESOURCE_URL", strings.TrimRight(issuerURL, "/")+"/mcp")
	appOrigin := envOr("AGENT_MCP_APP_ORIGIN", "https://app.askloyal.com")

	gateMode, err := agentmcp.ParseGateMode(os.Getenv("AGENT_BETA_GATE_MODE"))
	if err != nil {
		slog.Error("invalid gate mode", "error", err)
		os.Exit(1)
	}

	tokenSecret, err := engine.OptionalCredential("AGENT_MCP_TOKEN_SECRET")
	if err != nil || strings.TrimSpace(tokenSecret) == "" {
		tokenSecret, _ = engine.OptionalCredential("AUTH_JWT_SECRET")
	}
	if strings.TrimSpace(tokenSecret) == "" {
		slog.Error("AGENT_MCP_TOKEN_SECRET (or fallback AUTH_JWT_SECRET) is required")
		os.Exit(1)
	}

	appDB := openPool(ctx, "WEB_APP_DATABASE_URL", 6)
	if appDB != nil {
		defer appDB.Close()
	}
	yieldDB := openPool(ctx, "WEB_YIELD_DATABASE_URL", 4)
	if yieldDB == nil {
		yieldDB = openPool(ctx, "YIELD_DATABASE_URL", 4)
	}
	if yieldDB != nil {
		defer yieldDB.Close()
	}

	var rpcClient *chain.Client
	if endpoint, credErr := engine.OptionalCredential("WEB_SOLANA_RPC_URL"); credErr == nil && strings.TrimSpace(endpoint) != "" {
		c, cErr := chain.New(endpoint, 10*time.Second)
		if cErr != nil {
			slog.Warn("invalid WEB_SOLANA_RPC_URL", "error", cErr)
		} else {
			rpcClient = c
		}
	}

	var store agentmcp.Store
	var betaChecker agentmcp.BetaChecker
	if appDB != nil {
		grantCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if webapp.GrantsHeld(grantCtx, appDB, "agent auth", webapp.AgentAuthGrants) {
			store = agentmcp.NewPGStore(appDB)
		} else {
			slog.Warn("WEB_APP_DATABASE_URL role lacks AgentAuthGrants; refusing to fall back silently in prod")
		}
		if webapp.GrantsHeld(grantCtx, appDB, "agent beta", webapp.AgentBetaGrants) {
			betaStore := webapp.NewAgentBetaStore(appDB)
			betaChecker = agentmcp.BetaCheckerFunc(func(ctx context.Context, wallet string) (bool, error) {
				rec, err := betaStore.Status(ctx, wallet)
				if err != nil {
					return false, err
				}
				return rec.Admitted, nil
			})
		}
		cancel()
	}
	if store == nil {
		if envOr("LOYAL_AGENT_MCP_ALLOW_MEMORY", "") == "1" {
			slog.Warn("starting loyal-agent-mcp with in-memory store (dev mode)")
			store = agentmcp.NewMemoryStore()
		} else {
			slog.Error("agent auth Postgres store unavailable; configure WEB_APP_DATABASE_URL and run migration 0035")
			os.Exit(1)
		}
	}

	var emReader *earnmax.Reader
	if rpcClient != nil {
		emReader = earnmax.NewReader(rpcClient, yieldDB)
	}

	portfolio := &agentmcp.LivePortfolioReader{
		Chain:   rpcClient,
		YieldDB: yieldDB,
		EarnMax: emReader,
		Store:   store,
	}

	relay := bridge.NewRelay()
	if k, err := engine.OptionalCredential("RELAY_API_KEY"); err == nil && strings.TrimSpace(k) != "" {
		relay.APIKey = strings.TrimSpace(k)
	}
	if r := strings.TrimSpace(os.Getenv("RELAY_APP_FEE_RECIPIENT")); r != "" {
		relay.AppFeeRecipient = r
	}
	jupKey, _ := engine.OptionalCredential("JUPITER_API_KEY")
	resendKey, _ := engine.OptionalCredential("RESEND_API_KEY")

	var walletPush *webapp.WalletPush
	if appDB != nil {
		osAppID, _ := engine.OptionalCredential("ONESIGNAL_APP_ID")
		if strings.TrimSpace(osAppID) == "" {
			osAppID = os.Getenv("ONESIGNAL_APP_ID")
		}
		osAppID = strings.TrimSpace(osAppID)
		osKey, _ := engine.OptionalCredential("ONESIGNAL_REST_API_KEY")
		if osAppID != "" && strings.TrimSpace(osKey) != "" {
			walletPush = webapp.NewWalletPush(appDB, webapp.OneSignalConfig{
				AppID:             osAppID,
				RESTAPIKey:        strings.TrimSpace(osKey),
				AlertsChannelID:   strings.TrimSpace(os.Getenv("ONESIGNAL_ALERTS_CHANNEL_ID")),
				EarningsChannelID: strings.TrimSpace(os.Getenv("ONESIGNAL_EARNINGS_CHANNEL_ID")),
			}, "")
		}
	}

	alerts := webapp.NewAgentAlertDispatcher(appDB, walletPush, webapp.AgentEmailConfig{
		ResendAPIKey: resendKey,
		From:         os.Getenv("AGENT_ALERTS_EMAIL_FROM"),
	})

	var cosigner agentkms.CoSigner
	if kmsKeyID := strings.TrimSpace(os.Getenv("AGENT_KMS_KEY_ID")); kmsKeyID != "" {
		signer, kErr := agentkms.NewKMSEd25519Signer(agentkms.KMSConfig{
			Region: envOr("AGENT_KMS_REGION", agentkms.DefaultRegion),
			KeyID:  kmsKeyID,
		})
		if kErr != nil {
			slog.Warn("invalid AGENT_KMS_KEY_ID", "error", kErr)
		} else {
			cosigner = signer
		}
	}

	registry := prometheus.NewRegistry()
	agentMetrics := agentmcp.NewMetrics(registry)

	svc, err := agentmcp.NewService(agentmcp.Config{
		IssuerURL:   issuerURL,
		ResourceURL: resourceURL,
		AppOrigin:   appOrigin,
		TokenSealer: newHS256TokenSealer([]byte(tokenSecret)),
		GateMode:    gateMode,
		BetaChecker: betaChecker,
		Store:       store,
		Portfolio:   portfolio,
		RPC:         rpcClient,
		Bridge:      relay,
		Jupiter:     agentmcp.NewJupiterClient(os.Getenv("JUPITER_API_BASE_URL"), jupKey),
		Alerts:      alerts,
		CoSigner:    cosigner,
		Metrics:     agentMetrics,
		Ready: func() bool {
			if appDB == nil {
				return true
			}
			pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			return appDB.Ping(pingCtx) == nil
		},
	})
	if err != nil {
		slog.Error("failed to initialize agentmcp service", "error", err)
		os.Exit(1)
	}

	if metricsAddr != "" && metricsAddr != "none" {
		metrics, mErr := engine.ListenMetrics(metricsAddr, registry)
		if mErr != nil {
			slog.Warn("failed to listen metrics", "addr", metricsAddr, "error", mErr)
		} else {
			go func() {
				if runErr := metrics.Run(ctx); runErr != nil && !errors.Is(runErr, context.Canceled) {
					slog.Error("loyal-agent-mcp metrics", "error", runErr)
				}
			}()
		}
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           svc.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("loyal-agent-mcp listening", "addr", addr, "issuer", issuerURL, "gate_mode", gateMode)
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("listen %s: %w", addr, serveErr)
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	case serveErr := <-errCh:
		if serveErr != nil {
			slog.Error("server exited with error", "error", serveErr)
			os.Exit(1)
		}
	}
}
