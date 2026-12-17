package webapp

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp"
)

type agentRoutes struct {
	auth      *Auth
	service   *agentmcp.Service
	principal func(context.Context, SessionInput) (Principal, error)
}

func newAgentRoutes(auth *Auth, svc *agentmcp.Service) agentRoutes {
	r := agentRoutes{auth: auth, service: svc}
	if auth != nil {
		r.principal = auth.Principal
	}
	return r
}

func (r agentRoutes) resolvePrincipal(ctx context.Context, in SessionInput) (Principal, error) {
	if r.principal == nil {
		return Principal{}, huma.Error401Unauthorized("unauthenticated")
	}
	p, err := r.principal(ctx, in)
	if err != nil {
		var authErr *AuthError
		if errors.As(err, &authErr) {
			return Principal{}, huma.NewError(authErr.Failure.Status(), authErr.Failure.Code())
		}
		return Principal{}, huma.Error401Unauthorized("unauthenticated")
	}
	return p, nil
}

func mapAgentError(err error) error {
	switch {
	case errors.Is(err, agentmcp.ErrBetaAccessRequired):
		return huma.Error403Forbidden("beta_access_required")
	case errors.Is(err, agentmcp.ErrNotFound):
		return huma.Error404NotFound("not_found")
	case errors.Is(err, agentmcp.ErrInvalidRedirectURI):
		return huma.Error400BadRequest("invalid_redirect_uri")
	case errors.Is(err, agentmcp.ErrInvalidClient):
		return huma.Error400BadRequest("invalid_client")
	case errors.Is(err, agentmcp.ErrInvalidPKCE):
		return huma.Error400BadRequest("invalid_pkce")
	case errors.Is(err, agentmcp.ErrExpired):
		return huma.Error410Gone("expired")
	case errors.Is(err, agentmcp.ErrAlreadyConsumed):
		return huma.Error409Conflict("already_consumed")
	default:
		return huma.Error500InternalServerError("internal_error")
	}
}

type agentGrantsListOutput struct {
	Body struct {
		Grants          []agentmcp.Grant            `json:"grants"`
		Activity        []agentmcp.AuditEvent       `json:"activity"`
		AllPaused       bool                        `json:"allPaused"`
		SpendingSummary agentmcp.SpendingCapSummary `json:"spendingSummary"`
	}
}

type agentGrantPathInput struct {
	SessionInput
	GrantID string `path:"grantId"`
}

type agentGrantOutput struct {
	Body struct {
		Grant agentmcp.Grant `json:"grant"`
	}
}

type agentBulkStatusOutput struct {
	Body struct {
		Updated int `json:"updated"`
	}
}

type agentCreateKeyInput struct {
	SessionInput
	Body agentmcp.CreateAPIKeyRequest
}

type agentCreateKeyOutput struct {
	Body agentmcp.CreateAPIKeyResponse
}

type agentOAuthApproveInput struct {
	SessionInput
	Body agentmcp.OAuthApproveRequest
}

type agentOAuthApproveOutput struct {
	Body agentmcp.OAuthApproveResponse
}

type agentPairDecisionInput struct {
	SessionInput
	Body struct {
		UserCode   string              `json:"userCode"`
		Scopes     []string            `json:"scopes,omitempty"`
		Guardrails agentmcp.Guardrails `json:"guardrails,omitempty"`
	}
}

type agentPairLookupInput struct {
	SessionInput
	UserCode string `path:"userCode"`
}

type agentPairLookupOutput struct {
	Body struct {
		UserCode        string   `json:"userCode"`
		AgentName       string   `json:"agentName"`
		RequestedScopes []string `json:"requestedScopes"`
		Status          string   `json:"status"`
		ExpiresAt       string   `json:"expiresAt"`
	}
}

type agentOKOutput struct {
	Body struct {
		OK bool `json:"ok"`
	}
}

type agentIntentsListInput struct {
	SessionInput
	Status string `query:"status"`
}

type agentIntentsListOutput struct {
	Body struct {
		Intents []agentmcp.ApprovalIntent `json:"intents"`
	}
}

type agentIntentPathInput struct {
	SessionInput
	IntentID string `path:"intentId"`
}

type agentIntentSubmitInput struct {
	SessionInput
	IntentID string `path:"intentId"`
	Body     struct {
		TxSignature string `json:"txSignature"`
	}
}

type agentIntentOutput struct {
	Body struct {
		Intent agentmcp.ApprovalIntent `json:"intent"`
	}
}

type agentPoliciesListOutput struct {
	Body struct {
		Policies []agentmcp.SquadsPolicyRecord `json:"policies"`
	}
}

type agentPreparePolicyOutput struct {
	Body agentmcp.PreparePolicyTxResponse
}

type agentPoliciesConfirmInput struct {
	SessionInput
	Body struct {
		PolicyPDAs  []string `json:"policyPdas"`
		TxSignature string   `json:"txSignature"`
	}
}

type agentPoliciesRevokePrepareInput struct {
	SessionInput
	Body struct {
		PolicyPDAs []string `json:"policyPdas,omitempty"`
	}
}

type agentUpdateGuardrailsInput struct {
	SessionInput
	GrantID string              `path:"grantId"`
	Body    agentmcp.Guardrails
}

type agentSpendingSummaryOutput struct {
	Body agentmcp.SpendingCapSummary
}

type agentOpenCapPrepareInput struct {
	SessionInput
	Body struct {
		Enabled     bool `json:"enabled"`
		PerTxCapUSD int  `json:"perTxCapUsd,omitempty"`
		DailyCapUSD int  `json:"dailyCapUsd,omitempty"`
	}
}

type agentTrustedDestCreateInput struct {
	SessionInput
	Body struct {
		Label       string `json:"label"`
		Address     string `json:"address"`
		Network     string `json:"network,omitempty"`
		PerTxCapUSD int    `json:"perTxCapUsd"`
		DailyCapUSD int    `json:"dailyCapUsd"`
	}
}

type agentTrustedDestPathInput struct {
	SessionInput
	DestinationID string `path:"destinationId"`
}

type agentTrustedDestMutateOutput struct {
	Body struct {
		Destination agentmcp.TrustedDestinationRecord `json:"destination"`
		PolicyTx    agentmcp.PreparePolicyTxResponse  `json:"policyTx"`
	}
}

func (r agentRoutes) register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "agent-grants-list",
		Method:      http.MethodGet,
		Path:        "/api/agent/grants",
		Summary:     "List connected AI agent grants and recent activity",
	}, func(ctx context.Context, in *SessionInput) (*agentGrantsListOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		wallet := p.Wallet.String()
		grants, err := r.service.Store().ListGrantsByWallet(ctx, wallet)
		if err != nil {
			return nil, mapAgentError(err)
		}
		events, err := r.service.Store().ListAuditEventsByWallet(ctx, wallet, 30)
		if err != nil {
			return nil, mapAgentError(err)
		}
		if grants == nil {
			grants = []agentmcp.Grant{}
		}
		if events == nil {
			events = []agentmcp.AuditEvent{}
		}
		allPaused := len(grants) > 0
		for _, g := range grants {
			if g.Status == "active" {
				allPaused = false
				break
			}
		}
		out := &agentGrantsListOutput{}
		out.Body.Grants = grants
		out.Body.Activity = events
		out.Body.AllPaused = allPaused
		out.Body.SpendingSummary = r.service.GetSpendingCapSummary(ctx, wallet)
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grant-pause",
		Method:      http.MethodPost,
		Path:        "/api/agent/grants/{grantId}/pause",
		Summary:     "Pause an individual connected AI agent grant",
	}, func(ctx context.Context, in *agentGrantPathInput) (*agentGrantOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		g, err := r.service.Store().SetGrantStatus(ctx, p.Wallet.String(), strings.TrimSpace(in.GrantID), "paused", now)
		if err != nil {
			return nil, mapAgentError(err)
		}
		gid := g.ID
		_ = r.service.Store().AppendAuditEvent(ctx, agentmcp.AuditEvent{
			GrantID:       &gid,
			WalletAddress: p.Wallet.String(),
			Assistant:     g.Assistant,
			EventKind:     "grant_pause",
			Outcome:       "ok",
		})
		out := &agentGrantOutput{}
		out.Body.Grant = g
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grant-resume",
		Method:      http.MethodPost,
		Path:        "/api/agent/grants/{grantId}/resume",
		Summary:     "Resume a paused AI agent grant",
	}, func(ctx context.Context, in *agentGrantPathInput) (*agentGrantOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		g, err := r.service.Store().SetGrantStatus(ctx, p.Wallet.String(), strings.TrimSpace(in.GrantID), "active", now)
		if err != nil {
			return nil, mapAgentError(err)
		}
		gid := g.ID
		_ = r.service.Store().AppendAuditEvent(ctx, agentmcp.AuditEvent{
			GrantID:       &gid,
			WalletAddress: p.Wallet.String(),
			Assistant:     g.Assistant,
			EventKind:     "grant_resume",
			Outcome:       "ok",
		})
		out := &agentGrantOutput{}
		out.Body.Grant = g
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grant-revoke",
		Method:      http.MethodDelete,
		Path:        "/api/agent/grants/{grantId}",
		Summary:     "Revoke and disconnect an AI agent grant",
	}, func(ctx context.Context, in *agentGrantPathInput) (*agentOKOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		g, err := r.service.Store().SetGrantStatus(ctx, p.Wallet.String(), strings.TrimSpace(in.GrantID), "revoked", now)
		if err != nil {
			return nil, mapAgentError(err)
		}
		_ = r.service.Store().RevokeAPIKeysByGrant(ctx, g.ID, now)
		gid := g.ID
		_ = r.service.Store().AppendAuditEvent(ctx, agentmcp.AuditEvent{
			GrantID:       &gid,
			WalletAddress: p.Wallet.String(),
			Assistant:     g.Assistant,
			EventKind:     "grant_revoke",
			Outcome:       "ok",
		})
		out := &agentOKOutput{}
		out.Body.OK = true
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grants-pause-all",
		Method:      http.MethodPost,
		Path:        "/api/agent/grants/pause-all",
		Summary:     "Immediately pause all active AI agents for the current user",
	}, func(ctx context.Context, in *SessionInput) (*agentBulkStatusOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		n, err := r.service.Store().SetAllGrantsStatus(ctx, p.Wallet.String(), "active", "paused", time.Now().UTC())
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentBulkStatusOutput{}
		out.Body.Updated = n
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grants-resume-all",
		Method:      http.MethodPost,
		Path:        "/api/agent/grants/resume-all",
		Summary:     "Resume all paused AI agents for the current user",
	}, func(ctx context.Context, in *SessionInput) (*agentBulkStatusOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		n, err := r.service.Store().SetAllGrantsStatus(ctx, p.Wallet.String(), "paused", "active", time.Now().UTC())
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentBulkStatusOutput{}
		out.Body.Updated = n
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-keys-create",
		Method:      http.MethodPost,
		Path:        "/api/agent/keys",
		Summary:     "Create a scoped Agent API Key (shown once)",
	}, func(ctx context.Context, in *agentCreateKeyInput) (*agentCreateKeyOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		res, err := r.service.CreateAPIKeyForUser(ctx, p.Wallet.String(), p.Settings.String(), in.Body)
		if err != nil {
			return nil, mapAgentError(err)
		}
		return &agentCreateKeyOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-oauth-approve",
		Method:      http.MethodPost,
		Path:        "/api/agent/oauth/approve",
		Summary:     "Approve an OAuth 2.1 consent request and mint an authorization code",
	}, func(ctx context.Context, in *agentOAuthApproveInput) (*agentOAuthApproveOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		res, err := r.service.ApproveOAuthAuthorization(ctx, p.Wallet.String(), p.Settings.String(), in.Body)
		if err != nil {
			return nil, mapAgentError(err)
		}
		return &agentOAuthApproveOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-pair-lookup",
		Method:      http.MethodGet,
		Path:        "/api/agent/pair/{userCode}",
		Summary:     "Look up a pending Device Pairing session by user code",
	}, func(ctx context.Context, in *agentPairLookupInput) (*agentPairLookupOutput, error) {
		if _, err := r.resolvePrincipal(ctx, in.SessionInput); err != nil {
			return nil, err
		}
		session, err := r.service.Store().GetPairingByUserCode(ctx, strings.TrimSpace(in.UserCode))
		if err != nil {
			return nil, mapAgentError(err)
		}
		status := session.Status
		if status == "pending" && !time.Now().UTC().Before(session.ExpiresAt) {
			status = "expired"
		}
		scopes := session.RequestedScopes
		if scopes == nil {
			scopes = []string{}
		}
		out := &agentPairLookupOutput{}
		out.Body.UserCode = session.UserCode
		out.Body.AgentName = session.AgentName
		out.Body.RequestedScopes = scopes
		out.Body.Status = status
		out.Body.ExpiresAt = session.ExpiresAt.UTC().Format(time.RFC3339)
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-pair-approve",
		Method:      http.MethodPost,
		Path:        "/api/agent/pair/approve",
		Summary:     "Approve an autonomous agent Device Pairing code",
	}, func(ctx context.Context, in *agentPairDecisionInput) (*agentGrantOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		g, err := r.service.ApprovePairingForUser(ctx, p.Wallet.String(), p.Settings.String(), in.Body.UserCode, in.Body.Scopes, in.Body.Guardrails)
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentGrantOutput{}
		out.Body.Grant = g
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-pair-deny",
		Method:      http.MethodPost,
		Path:        "/api/agent/pair/deny",
		Summary:     "Deny an autonomous agent Device Pairing code",
	}, func(ctx context.Context, in *agentPairDecisionInput) (*agentOKOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		if err := r.service.DenyPairingForUser(ctx, p.Wallet.String(), in.Body.UserCode); err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentOKOutput{}
		out.Body.OK = true
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-intents-list",
		Method:      http.MethodGet,
		Path:        "/api/agent/intents",
		Summary:     "List AI agent transaction approval intents for the signed-in user",
	}, func(ctx context.Context, in *agentIntentsListInput) (*agentIntentsListOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		list, err := r.service.ListIntentsForUser(ctx, p.Wallet.String(), strings.TrimSpace(in.Status))
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentIntentsListOutput{}
		out.Body.Intents = list
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-intent-inspect",
		Method:      http.MethodGet,
		Path:        "/api/agent/intents/{intentId}",
		Summary:     "Inspect an AI agent approval intent and run a fresh Loyal RPC re-simulation",
	}, func(ctx context.Context, in *agentIntentPathInput) (*agentIntentOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		intent, err := r.service.InspectIntentForUser(ctx, p.Wallet.String(), in.IntentID)
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentIntentOutput{}
		out.Body.Intent = intent
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-intent-reject",
		Method:      http.MethodPost,
		Path:        "/api/agent/intents/{intentId}/reject",
		Summary:     "Reject a pending AI agent approval intent",
	}, func(ctx context.Context, in *agentIntentPathInput) (*agentIntentOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		intent, err := r.service.RejectIntentForUser(ctx, p.Wallet.String(), in.IntentID)
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentIntentOutput{}
		out.Body.Intent = intent
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-intent-submit",
		Method:      http.MethodPost,
		Path:        "/api/agent/intents/{intentId}/submit",
		Summary:     "Record the user-signed transaction signature for a pending approval intent",
	}, func(ctx context.Context, in *agentIntentSubmitInput) (*agentIntentOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		intent, err := r.service.RecordSignedIntentForUser(ctx, p.Wallet.String(), in.IntentID, in.Body.TxSignature)
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentIntentOutput{}
		out.Body.Intent = intent
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-list",
		Method:      http.MethodGet,
		Path:        "/api/agent/policies",
		Summary:     "List on-chain Squads AI agent policies for the signed-in user",
	}, func(ctx context.Context, in *SessionInput) (*agentPoliciesListOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		list, err := r.service.Store().ListSquadsPoliciesByWallet(ctx, p.Wallet.String())
		if err != nil {
			return nil, mapAgentError(err)
		}
		if list == nil {
			list = []agentmcp.SquadsPolicyRecord{}
		}
		out := &agentPoliciesListOutput{}
		out.Body.Policies = list
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-internal-prepare",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/internal/prepare",
		Summary:     "Build single-signature Squads Policy A + Policy B setup transaction for Move Inside Loyal",
	}, func(ctx context.Context, in *SessionInput) (*agentPreparePolicyOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		res, err := r.service.PrepareInternalMovesPolicySetup(ctx, p.Wallet.String(), p.Settings.String())
		if err != nil {
			return nil, mapAgentError(err)
		}
		return &agentPreparePolicyOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-confirm",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/confirm",
		Summary:     "Mark user-signed Squads agent policies active after on-chain confirmation",
	}, func(ctx context.Context, in *agentPoliciesConfirmInput) (*agentPoliciesListOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		updated, err := r.service.ConfirmPoliciesActivated(ctx, p.Wallet.String(), in.Body.PolicyPDAs, in.Body.TxSignature)
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentPoliciesListOutput{}
		out.Body.Policies = updated
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-revoke-prepare",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/revoke/prepare",
		Summary:     "Build trustless Squads PolicyRemove transaction reclaiming rent",
	}, func(ctx context.Context, in *agentPoliciesRevokePrepareInput) (*agentPreparePolicyOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		res, err := r.service.PreparePolicyRevoke(ctx, p.Wallet.String(), p.Settings.String(), in.Body.PolicyPDAs)
		if err != nil {
			return nil, mapAgentError(err)
		}
		return &agentPreparePolicyOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-revoke-confirm",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/revoke/confirm",
		Summary:     "Record confirmed on-chain Squads policy revocation",
	}, func(ctx context.Context, in *agentPoliciesConfirmInput) (*agentOKOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		if err := r.service.ConfirmPoliciesRevoked(ctx, p.Wallet.String(), in.Body.PolicyPDAs, in.Body.TxSignature); err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentOKOutput{}
		out.Body.OK = true
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-grant-guardrails-update",
		Method:      http.MethodPatch,
		Path:        "/api/agent/grants/{grantId}/guardrails",
		Summary:     "Update Earn MAX fee-bps, cooldown, and daily move guardrails for an agent grant",
	}, func(ctx context.Context, in *agentUpdateGuardrailsInput) (*agentGrantOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		g, err := r.service.Store().UpdateGrantGuardrails(ctx, p.Wallet.String(), strings.TrimSpace(in.GrantID), in.Body, time.Now().UTC())
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentGrantOutput{}
		out.Body.Grant = g
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-spending-limits-get",
		Method:      http.MethodGet,
		Path:        "/api/agent/spending-limits",
		Summary:     "Return active open daily spending cap, live 24h usage, and trusted destinations",
	}, func(ctx context.Context, in *SessionInput) (*agentSpendingSummaryOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		return &agentSpendingSummaryOutput{
			Body: r.service.GetSpendingCapSummary(ctx, p.Wallet.String()),
		}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-open-cap-prepare",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/open-cap/prepare",
		Summary:     "Build user-signed Squads SpendingLimit Policy C1 (open daily cap on Vault 0 USDC)",
	}, func(ctx context.Context, in *agentOpenCapPrepareInput) (*agentPreparePolicyOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		res, err := r.service.PrepareOpenCapPolicySetup(ctx, p.Wallet.String(), p.Settings.String(), in.Body.Enabled, in.Body.PerTxCapUSD, in.Body.DailyCapUSD)
		if err != nil {
			if errors.Is(err, agentmcp.ErrBetaAccessRequired) {
				return nil, mapAgentError(err)
			}
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &agentPreparePolicyOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-policies-trusted-prepare",
		Method:      http.MethodPost,
		Path:        "/api/agent/policies/trusted/prepare",
		Summary:     "Build user-signed Squads SpendingLimit Policy C2 for saved trusted destinations",
	}, func(ctx context.Context, in *SessionInput) (*agentPreparePolicyOutput, error) {
		p, err := r.resolvePrincipal(ctx, *in)
		if err != nil {
			return nil, err
		}
		res, err := r.service.PrepareTrustedDestinationsPolicySetup(ctx, p.Wallet.String(), p.Settings.String())
		if err != nil {
			if errors.Is(err, agentmcp.ErrBetaAccessRequired) {
				return nil, mapAgentError(err)
			}
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &agentPreparePolicyOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-trusted-destinations-create",
		Method:      http.MethodPost,
		Path:        "/api/agent/trusted-destinations",
		Summary:     "Save a trusted destination and build the updated Policy C2 transaction",
	}, func(ctx context.Context, in *agentTrustedDestCreateInput) (*agentTrustedDestMutateOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		label := strings.TrimSpace(in.Body.Label)
		addr := strings.TrimSpace(in.Body.Address)
		if label == "" || addr == "" {
			return nil, huma.Error400BadRequest("label and address are required")
		}
		if _, pkErr := solana.PublicKeyFromBase58(addr); pkErr != nil {
			return nil, huma.Error400BadRequest("address must be a valid Solana base58 public key")
		}
		perTx := in.Body.PerTxCapUSD
		daily := in.Body.DailyCapUSD
		if perTx < agentmcp.MinSpendingCapUSD || daily < perTx {
			return nil, huma.Error400BadRequest("invalid per-transfer or daily cap")
		}
		network := strings.ToLower(strings.TrimSpace(in.Body.Network))
		if network == "" {
			network = "solana"
		}
		rec, err := r.service.Store().UpsertTrustedDestination(ctx, agentmcp.TrustedDestinationRecord{
			WalletAddress: p.Wallet.String(),
			SettingsPDA:   p.Settings.String(),
			Label:         label,
			Address:       addr,
			Network:       network,
			PerTxCapUSD:   perTx,
			DailyCapUSD:   daily,
			Status:        "active",
		})
		if err != nil {
			return nil, mapAgentError(err)
		}
		policyTx, err := r.service.PrepareTrustedDestinationsPolicySetup(ctx, p.Wallet.String(), p.Settings.String())
		if err != nil {
			return nil, mapAgentError(err)
		}
		out := &agentTrustedDestMutateOutput{}
		out.Body.Destination = rec
		out.Body.PolicyTx = policyTx
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "agent-trusted-destinations-delete",
		Method:      http.MethodDelete,
		Path:        "/api/agent/trusted-destinations/{destinationId}",
		Summary:     "Remove a trusted destination and build the updated Policy C2 transaction",
	}, func(ctx context.Context, in *agentTrustedDestPathInput) (*agentTrustedDestMutateOutput, error) {
		p, err := r.resolvePrincipal(ctx, in.SessionInput)
		if err != nil {
			return nil, err
		}
		removed, err := r.service.Store().RemoveTrustedDestination(ctx, p.Wallet.String(), strings.TrimSpace(in.DestinationID), time.Now().UTC())
		if err != nil {
			return nil, mapAgentError(err)
		}
		policyTx, err := r.service.PrepareTrustedDestinationsPolicySetup(ctx, p.Wallet.String(), p.Settings.String())
		if err != nil && !errors.Is(err, agentmcp.ErrNotFound) {
			return nil, mapAgentError(err)
		}
		out := &agentTrustedDestMutateOutput{}
		out.Body.Destination = removed
		out.Body.PolicyTx = policyTx
		return out, nil
	})
}
