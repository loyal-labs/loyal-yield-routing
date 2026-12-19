package agentmcp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/solana-foundation/solana-go/v2"
	"golang.org/x/time/rate"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
)

// CoSigner is the narrow consumer-side signing interface satisfied by
// internal/agentkms (used exclusively in cmd/loyal-agent-mcp). loyal-web uses
// NewReadOnlyCoSigner so it can build user-signed PolicyCreate transactions
// without ever linking AWS KMS credentials or signing code.
type CoSigner interface {
	KeyAlias() string
	PublicKey(ctx context.Context) (solana.PublicKey, error)
	SignMessage(ctx context.Context, message []byte) (solana.Signature, error)
	SignTransaction(ctx context.Context, tx *solana.Transaction) error
}

type readOnlyCoSigner struct {
	pub   solana.PublicKey
	alias string
}

// NewReadOnlyCoSigner wraps a co-signer public key for policy preparation
// surfaces (like loyal-web) that must never hold signing capability.
func NewReadOnlyCoSigner(pub solana.PublicKey, alias string) CoSigner {
	if strings.TrimSpace(alias) == "" {
		alias = "alias/agent-cosigner-active"
	}
	return readOnlyCoSigner{pub: pub, alias: strings.TrimSpace(alias)}
}

func (r readOnlyCoSigner) KeyAlias() string { return r.alias }

func (r readOnlyCoSigner) PublicKey(context.Context) (solana.PublicKey, error) {
	if r.pub.IsZero() {
		return solana.PublicKey{}, errors.New("agent co-signer public key is not configured")
	}
	return r.pub, nil
}

func (r readOnlyCoSigner) SignMessage(context.Context, []byte) (solana.Signature, error) {
	return solana.Signature{}, errors.New("signing is disabled on this read-only surface")
}

func (r readOnlyCoSigner) SignTransaction(context.Context, *solana.Transaction) error {
	return errors.New("signing is disabled on this read-only surface")
}

// AccessTokenSealer seals and verifies MCP OAuth access tokens. Keeping HS256
// construction in cmd/loyal-agent-mcp preserves loyal-web's signer isolation.
type AccessTokenSealer interface {
	Seal(payload []byte) string
	Verify(raw, audience string, now time.Time) ([]byte, error)
}

type Config struct {
	IssuerURL     string // e.g. https://mcp.askloyal.com
	ResourceURL   string // e.g. https://mcp.askloyal.com/mcp
	AppOrigin     string // e.g. https://app.askloyal.com
	TokenSealer   AccessTokenSealer
	GateMode      GateMode
	BetaChecker   BetaChecker
	Store         Store
	Portfolio     PortfolioReader
	RPC           txguard.RPCClient
	Bridge        BridgeQuoter
	Jupiter       JupiterRouter
	Alerts        AlertDispatcher
	CoSigner      CoSigner
	Broadcaster   TxBroadcaster
	EarnMaxQuoter EarnMaxMoveQuoter
	Vault1Handoff Vault1HandoffCoordinator
	FeePayer      solana.PublicKey
	Metrics       *Metrics
	CIMD          *CIMDFetcher
	Now           func() time.Time
	Ready         func() bool
}

type Service struct {
	cfg       Config
	store     Store
	portfolio PortfolioReader
	cimd      *CIMDFetcher
	metrics   *Metrics

	rateMu   sync.Mutex
	limiters map[string]*rate.Limiter
}

func NewService(cfg Config) (*Service, error) {
	if cfg.IssuerURL == "" {
		cfg.IssuerURL = "https://mcp.askloyal.com"
	}
	if cfg.ResourceURL == "" {
		cfg.ResourceURL = strings.TrimRight(cfg.IssuerURL, "/") + "/mcp"
	}
	if cfg.AppOrigin == "" {
		cfg.AppOrigin = "https://app.askloyal.com"
	}
	if cfg.GateMode == "" {
		cfg.GateMode = GateModeInviteOnly
	}
	if cfg.Store == nil {
		cfg.Store = NewMemoryStore()
	}
	if cfg.Portfolio == nil {
		cfg.Portfolio = &LivePortfolioReader{Store: cfg.Store, Now: cfg.Now}
	}
	if cfg.CIMD == nil {
		cfg.CIMD = NewCIMDFetcher(nil, cfg.Now)
	}

	return &Service{
		cfg:       cfg,
		store:     cfg.Store,
		portfolio: cfg.Portfolio,
		cimd:      cfg.CIMD,
		metrics:   cfg.Metrics,
		limiters:  map[string]*rate.Limiter{},
	}, nil
}

func (s *Service) Store() Store { return s.store }

func (s *Service) allowRate(ip, bucket string) bool {
	key := bucket + ":" + ip
	s.rateMu.Lock()
	lim, ok := s.limiters[key]
	if !ok {
		if len(s.limiters) > 4096 {
			s.limiters = map[string]*rate.Limiter{}
		}
		lim = rate.NewLimiter(rate.Every(6*time.Second), 10)
		s.limiters[key] = lim
	}
	s.rateMu.Unlock()
	return lim.Allow()
}

func isLoopbackPeer(remoteAddr string) (host string, loopback bool) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil {
		return host, false
	}
	return host, ip.IsLoopback()
}

func clientIP(r *http.Request) string {
	host, loopback := isLoopbackPeer(r.RemoteAddr)
	if loopback {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			if ip := net.ParseIP(cf); ip != nil {
				return ip.String()
			}
		}
		xffValues := r.Header.Values("X-Forwarded-For")
		for i := len(xffValues) - 1; i >= 0; i-- {
			parts := strings.Split(xffValues[i], ",")
			for j := len(parts) - 1; j >= 0; j-- {
				if ip := net.ParseIP(strings.TrimSpace(parts[j])); ip != nil && !ip.IsLoopback() {
					return ip.String()
				}
			}
		}
	}
	return host
}

func (s *Service) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(securityHeaders)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.cfg.Ready != nil && !s.cfg.Ready() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	// Public hosted agent onboarding spec
	r.Get("/connect.md", s.handleConnectMarkdown)

	// RFC 9728 Protected Resource Metadata (root + path-scoped)
	r.Get("/.well-known/oauth-protected-resource", s.handleProtectedResourceMetadata)
	r.Get("/.well-known/oauth-protected-resource/mcp", s.handleProtectedResourceMetadata)

	// RFC 8414 Authorization Server Metadata + OpenID Discovery alias
	r.Get("/.well-known/oauth-authorization-server", s.handleAuthorizationServerMetadata)
	r.Get("/.well-known/openid-configuration", s.handleAuthorizationServerMetadata)

	// OAuth 2.1 DCR, Token & Revocation endpoints
	r.Post("/oauth/register", s.handleDCR)
	r.Post("/oauth/token", s.handleToken)
	r.Post("/oauth/revoke", s.handleRevoke)

	// Public autonomous Device Pairing start & poll
	r.Post("/api/v1/agent/pair/start", s.handlePairStart)
	r.Post("/api/v1/agent/pair/poll", s.handlePairPoll)

	// Authenticated Streamable HTTP Remote MCP + shared REST read endpoints
	r.Group(func(authed chi.Router) {
		authed.Use(s.requireAgentAuth)

		authed.Post("/mcp", s.handleMCPPost)
		authed.Get("/mcp", s.handleMCPGet)
		authed.Delete("/mcp", s.handleMCPDelete)

		authed.Get("/api/v1/agent/overview", s.handleRESTOverview)
		authed.Get("/api/v1/agent/history", s.handleRESTHistory)
		authed.Get("/api/v1/agent/permissions", s.handleRESTPermissions)
		authed.Get("/api/v1/agent/requests/{requestId}", s.handleRESTRequestStatus)
	})

	return r
}

func (s *Service) handleRESTOverview(w http.ResponseWriter, r *http.Request) {
	ac, _ := AuthFromContext(r.Context())
	if !ac.Grant.HasScope(ScopeRead) {
		writeOAuthError(w, http.StatusForbidden, "insufficient_scope", "read scope required")
		return
	}
	overview, err := s.portfolio.AccountOverview(r.Context(), ac.WalletAddress, ac.SettingsPDA)
	if err != nil {
		writeOAuthError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

func (s *Service) handleRESTHistory(w http.ResponseWriter, r *http.Request) {
	ac, _ := AuthFromContext(r.Context())
	if !ac.Grant.HasScope(ScopeRead) {
		writeOAuthError(w, http.StatusForbidden, "insufficient_scope", "read scope required")
		return
	}
	q := r.URL.Query()
	hist, err := s.portfolio.History(r.Context(), ac.WalletAddress, ac.SettingsPDA, q.Get("period"), q.Get("kind"), 20)
	if err != nil {
		writeOAuthError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, hist)
}

func (s *Service) handleRESTPermissions(w http.ResponseWriter, r *http.Request) {
	ac, _ := AuthFromContext(r.Context())
	if !ac.Grant.HasScope(ScopeRead) {
		writeOAuthError(w, http.StatusForbidden, "insufficient_scope", "read scope required")
		return
	}
	writeJSON(w, http.StatusOK, buildPermissionsView(ac.Grant, s.nowUTC()))
}

func (s *Service) handleRESTRequestStatus(w http.ResponseWriter, r *http.Request) {
	ac, _ := AuthFromContext(r.Context())
	if !ac.Grant.HasScope(ScopeRead) {
		writeOAuthError(w, http.StatusForbidden, "insufficient_scope", "read scope required")
		return
	}
	reqID := strings.TrimSpace(chi.URLParam(r, "requestId"))
	st, err := s.lookupRequestStatus(r.Context(), ac.WalletAddress, ac.SettingsPDA, reqID)
	if err != nil {
		writeOAuthError(w, http.StatusBadGateway, "upstream_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
