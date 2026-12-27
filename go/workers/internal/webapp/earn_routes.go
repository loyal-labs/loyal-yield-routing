package webapp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/bridge"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
)

const earnPolicyRotatePreparePath = "/api/smart-accounts/earn/policy/rotate/prepare"

var (
	retiredCompromisedRouterSigner        = earnprep.RetiredCompromisedRouterSigner
	retiredCompromisedLegacyAuthority     = earnprep.CompromisedLegacyAuthority
	retiredCompromisedInterimRouterSigner = earnprep.CompromisedInterimRouterSigner
)

func isCompromisedPolicySigner(key solana.PublicKey) bool {
	return earnprep.IsCompromisedPolicySigner(key)
}

type Earn struct {
	YieldDB                 *pgxpool.Pool
	Chain                   *chain.Client
	Cluster                 SolanaCluster
	PolicySigner            solana.PublicKey
	CompromisedPolicySigner bool
	Session                 *jwt.Signer
	Sponsor                 *earnprep.Sponsor
	Realtime                *jwt.RealtimeIssuer
	RealtimeURL             string
	SponsorChain            SponsorChain
	HTTP                    *http.Client
	Relay                   *bridge.Relay
	OTLP                    *OTLP
	Privy                   *Privy
	WalletAuth              *WalletAuth
	Timescale               *pgxpool.Pool
	Push                    *WalletPush
	CampaignPush            *WalletPush
	Granted                 map[string]bool
	Refusals                *SponsorRefusals
	TestWallets             TestWallets

	MixpanelCohortSecret string
	SweepNotifySecret    string
}

type OTLP struct {
	Endpoint     *url.URL
	IngestionKey string
}

type Privy struct {
	AppID               string
	AppSecret           string
	CookieParentDomains []string
}

type earnRoutes struct {
	auth                    *Auth
	appDB                   *pgxpool.Pool
	bridgeQuotes            *limiters
	tokens                  *webTokens
	compromisedPolicySigner bool
	Earn
}

func newEarnRoutes(auth *Auth, appDB *pgxpool.Pool, earn Earn) earnRoutes {
	if earn.HTTP == nil {
		earn.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if earn.Relay == nil {
		earn.Relay = bridge.NewRelay()
	}
	if earn.SponsorChain == nil && earn.Chain != nil {
		earn.SponsorChain = earn.Chain
	}
	if earn.CompromisedPolicySigner || isCompromisedPolicySigner(earn.PolicySigner) {
		slog.Error("refusing to serve Earn routes with compromised PolicySigner", "policySigner", earn.PolicySigner.String())
		// Fail closed: clear all family grants and zero the compromised signer
		// so registerEarn refuses to mount any Earn routes.
		earn.Granted = nil
		earn.PolicySigner = solana.PublicKey{}
		earn.CompromisedPolicySigner = true
		return earnRoutes{
			auth:                    auth,
			appDB:                   appDB,
			bridgeQuotes:            newLimiters(),
			compromisedPolicySigner: true,
			Earn:                    earn,
		}
	}
	return earnRoutes{auth: auth, appDB: appDB, bridgeQuotes: newLimiters(), Earn: earn}
}

func (h earnRoutes) policySignerCompromised() bool {
	return h.compromisedPolicySigner || h.CompromisedPolicySigner || isCompromisedPolicySigner(h.PolicySigner)
}

func (h earnRoutes) requireActivePolicySigner() error {
	if h.policySignerCompromised() {
		return earnError(http.StatusServiceUnavailable, "policy_signer_compromised",
			"Earn policy signer is configured to a retired compromised key and cannot serve requests.")
	}
	if h.PolicySigner.IsZero() {
		return earnError(http.StatusServiceUnavailable, "policy_signer_unavailable",
			"Earn policy signer is not configured.")
	}
	return nil
}

type earnPolicyRotatePrepareInput struct {
	SessionInput
	IdleUSDC string `query:"idleUsdc" enum:"return,keep" doc:"What to do with USDC that sits idle in the Earn vault. Left out, it is returned only to a wallet without an Earn position"`
}

type earnPolicyRotatePrepareOutput struct {
	Body EarnPolicyRotatePrepareResponse
}

func (h earnRoutes) registerPolicyRotatePrepare(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "post-earn-policy-rotate-prepare",
		Method:      http.MethodPost,
		Path:        earnPolicyRotatePreparePath,
		Summary:     "Prepare atomic user-signed Earn policy rotation off the retired 62JLk signer",
		Responses:   errorResponses[routeError](api, 401, 409, 500, 503),
	}, h.earnPolicyRotatePrepare)
}

func (h earnRoutes) earnPolicyRotatePrepare(ctx context.Context, in *earnPolicyRotatePrepareInput) (*earnPolicyRotatePrepareOutput, error) {
	if err := h.requireActivePolicySigner(); err != nil {
		return nil, err
	}
	if h.Chain == nil {
		return nil, earnError(http.StatusServiceUnavailable, "chain_unavailable", "Solana RPC client is not configured.")
	}
	account, err := h.account(ctx, in.SessionInput)
	if err != nil {
		var refused *routeError
		if errors.As(err, &refused) {
			return nil, refused
		}
		if refused, ok := authRefusal(err); ok {
			return nil, refused
		}
		return nil, depositPrepareFailed(err)
	}

	response, err := h.prepareEarnPolicyRotation(ctx, account, in.IdleUSDC)
	if err == nil {
		err = h.requireRotationSol(ctx, account.Wallet, response.Transactions)
	}
	if err != nil {
		var refused *routeError
		if errors.As(err, &refused) {
			return nil, refused
		}
		return nil, depositPrepareUnavailable(account, err)
	}
	return &earnPolicyRotatePrepareOutput{Body: *response}, nil
}
