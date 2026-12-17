package agentmcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

type authContextKey struct{}

func AuthFromContext(ctx context.Context) (AuthContext, bool) {
	v, ok := ctx.Value(authContextKey{}).(AuthContext)
	return v, ok
}

func withAuthContext(ctx context.Context, ac AuthContext) context.Context {
	return context.WithValue(ctx, authContextKey{}, ac)
}

func (s *Service) writeUnauthorized(w http.ResponseWriter, errCode, desc string) {
	metaURL := s.issuerURL() + "/.well-known/oauth-protected-resource"
	header := fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL)
	if errCode != "" {
		header += fmt.Sprintf(`, error="%s"`, errCode)
	}
	if desc != "" {
		header += fmt.Sprintf(`, error_description="%s"`, strings.ReplaceAll(desc, `"`, `'`))
	}
	w.Header().Set("WWW-Authenticate", header)
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"error":             errCode,
		"error_description": desc,
	})
}

func (s *Service) authenticateBearer(ctx context.Context, authHeader string) (AuthContext, string, string) {
	parts := strings.SplitN(strings.TrimSpace(authHeader), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return AuthContext{}, "invalid_token", "Missing Bearer token"
	}
	token := strings.TrimSpace(parts[1])
	now := s.nowUTC()

	// Path 1: Scoped Agent API Key (Dot / headless MCP clients)
	if strings.HasPrefix(token, APIKeyPrefix) {
		key, grant, err := s.store.LookupAPIKeyByHash(ctx, sha256Hex(token))
		if err != nil {
			return AuthContext{}, "invalid_token", "API key not recognized"
		}
		if key.RevokedAt != nil || !now.Before(key.ExpiresAt) || now.Sub(key.LastUsedAt) > IdleGrantLifetime {
			return AuthContext{}, "invalid_token", "API key expired or revoked"
		}
		if !grant.IsActive(now) {
			return AuthContext{}, "invalid_token", "Agent grant is paused, expired, or revoked"
		}
		if err := s.checkBetaAccess(ctx, grant.WalletAddress); err != nil {
			gid := grant.ID
			_ = s.store.AppendAuditEvent(ctx, AuditEvent{
				GrantID:       &gid,
				WalletAddress: grant.WalletAddress,
				Assistant:     grant.Assistant,
				EventKind:     "beta_denied",
				Outcome:       "denied",
				Detail:        map[string]any{"auth_method": "api_key"},
			})
			return AuthContext{}, "insufficient_scope", "Private beta access required"
		}
		_ = s.store.TouchAPIKey(ctx, key.ID, now)
		_ = s.store.TouchGrant(ctx, grant.ID, now)
		return AuthContext{
			Grant:         grant,
			WalletAddress: grant.WalletAddress,
			SettingsPDA:   grant.SettingsPDA,
			AuthMethod:    "api_key",
			APIKeyID:      key.ID,
		}, "", ""
	}

	// Path 2: OAuth 2.1 / Device Pairing 15-minute HS256 JWT
	claims, err := s.verifyAccessToken(token, now)
	if err != nil {
		return AuthContext{}, "invalid_token", "Access token is invalid or expired"
	}
	grant, err := s.store.GetGrant(ctx, claims.GrantID)
	if err != nil || !grant.IsActive(now) {
		return AuthContext{}, "invalid_token", "Agent grant is paused, expired, or revoked"
	}
	if err := s.checkBetaAccess(ctx, grant.WalletAddress); err != nil {
		gid := grant.ID
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			GrantID:       &gid,
			WalletAddress: grant.WalletAddress,
			Assistant:     grant.Assistant,
			EventKind:     "beta_denied",
			Outcome:       "denied",
			Detail:        map[string]any{"auth_method": "oauth_jwt"},
		})
		return AuthContext{}, "insufficient_scope", "Private beta access required"
	}
	_ = s.store.TouchGrant(ctx, grant.ID, now)
	return AuthContext{
		Grant:         grant,
		WalletAddress: grant.WalletAddress,
		SettingsPDA:   grant.SettingsPDA,
		AuthMethod:    "oauth_jwt",
	}, "", ""
}

func (s *Service) requireAgentAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ac, errCode, desc := s.authenticateBearer(r.Context(), r.Header.Get("Authorization"))
		if errCode != "" {
			if errCode == "insufficient_scope" {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource", error="insufficient_scope"`, s.issuerURL()))
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":             "beta_access_required",
					"error_description": desc,
				})
				return
			}
			s.writeUnauthorized(w, errCode, desc)
			return
		}
		next.ServeHTTP(w, r.WithContext(withAuthContext(r.Context(), ac)))
	})
}
