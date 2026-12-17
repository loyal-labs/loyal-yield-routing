package agentmcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/jwt"
)

type accessTokenClaims struct {
	Issuer   string   `json:"iss"`
	Subject  string   `json:"sub"`
	Audience string   `json:"aud"`
	GrantID  string   `json:"grant_id"`
	Settings string   `json:"settings_pda,omitempty"`
	Scopes   []string `json:"scopes"`
	IssuedAt int64    `json:"iat"`
	Expires  int64    `json:"exp"`
	TokenID  string   `json:"jti"`
}

func (s *Service) nowUTC() time.Time {
	if s.cfg.Now != nil {
		return s.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) issuerURL() string {
	return strings.TrimRight(s.cfg.IssuerURL, "/")
}

func (s *Service) resourceURL() string {
	if s.cfg.ResourceURL != "" {
		return strings.TrimRight(s.cfg.ResourceURL, "/")
	}
	return s.issuerURL() + "/mcp"
}

func (s *Service) appOrigin() string {
	return strings.TrimRight(s.cfg.AppOrigin, "/")
}

func (s *Service) checkBetaAccess(ctx context.Context, wallet string) error {
	if s.cfg.GateMode == GateModeOpen {
		return nil
	}
	if s.cfg.BetaChecker == nil {
		return ErrBetaAccessRequired
	}
	admitted, err := s.cfg.BetaChecker.IsAdmitted(ctx, wallet)
	if err != nil {
		return err
	}
	if !admitted {
		return ErrBetaAccessRequired
	}
	return nil
}

func (s *Service) mintAccessToken(grant Grant, resource string, now time.Time) (string, int, error) {
	if resource == "" {
		resource = s.resourceURL()
	}
	claims := accessTokenClaims{
		Issuer:   s.issuerURL(),
		Subject:  grant.WalletAddress,
		Audience: resource,
		GrantID:  grant.ID,
		Settings: grant.SettingsPDA,
		Scopes:   NormalizeScopes(grant.Scopes),
		IssuedAt: now.Unix(),
		Expires:  now.Add(AccessTokenTTL).Unix(),
		TokenID:  uuid.NewString(),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", 0, err
	}
	if s.cfg.TokenSealer == nil {
		return "", 0, errors.New("access token minting is not enabled on this service")
	}
	return s.cfg.TokenSealer.Seal(payload), int(AccessTokenTTL.Seconds()), nil
}

func (s *Service) mintRefreshToken(ctx context.Context, grant Grant, familyID, resource string, now time.Time) (string, error) {
	if familyID == "" {
		familyID = uuid.NewString()
	}
	if resource == "" {
		resource = s.resourceURL()
	}
	plain, err := randomToken(32)
	if err != nil {
		return "", err
	}
	idleExp := now.Add(IdleGrantLifetime)
	exp := grant.ExpiresAt
	if idleExp.Before(exp) {
		exp = idleExp
	}
	tok := RefreshToken{
		TokenHashSHA256: sha256Hex(plain),
		GrantID:         grant.ID,
		FamilyID:        familyID,
		Resource:        resource,
		ExpiresAt:       exp,
		CreatedAt:       now,
	}
	if err := s.store.CreateRefreshToken(ctx, tok); err != nil {
		return "", err
	}
	return plain, nil
}

func (s *Service) verifyAccessToken(raw string, now time.Time) (accessTokenClaims, error) {
	if s.cfg.TokenSealer == nil {
		return accessTokenClaims{}, errors.New("access token verification is not enabled on this service")
	}
	payload, err := s.cfg.TokenSealer.Verify(raw, s.resourceURL(), now)
	if err != nil {
		return accessTokenClaims{}, err
	}
	var claims accessTokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return accessTokenClaims{}, err
	}
	if claims.Issuer != s.issuerURL() || claims.GrantID == "" || claims.Subject == "" {
		return accessTokenClaims{}, jwt.ErrMalformed
	}
	return claims, nil
}

// ResolveClient loads an OAuth client from storage or fetches & caches its CIMD
// metadata document if clientID is an HTTPS URL.
func (s *Service) ResolveClient(ctx context.Context, clientID string) (OAuthClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		return OAuthClient{}, ErrInvalidClient
	}
	existing, err := s.store.GetOAuthClient(ctx, clientID)
	if err == nil {
		if existing.RegistrationKind != "cimd" || existing.MetadataFetchedAt == nil ||
			s.nowUTC().Sub(*existing.MetadataFetchedAt) < cimdCacheTTL {
			return existing, nil
		}
	}
	if IsCIMDClientID(clientID) {
		fetched, fetchErr := s.cimd.Fetch(ctx, clientID)
		if fetchErr != nil {
			if err == nil {
				// Return stale cache if upstream temporarily unreachable.
				return existing, nil
			}
			return OAuthClient{}, fetchErr
		}
		if upsertErr := s.store.UpsertOAuthClient(ctx, fetched); upsertErr != nil {
			return OAuthClient{}, upsertErr
		}
		return fetched, nil
	}
	return OAuthClient{}, ErrInvalidClient
}

// Discovery handlers (RFC 9728 & RFC 8414)
func (s *Service) handleProtectedResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 s.resourceURL(),
		"authorization_servers":    []string{s.issuerURL()},
		"scopes_supported":         AllSupportedScopes,
		"bearer_methods_supported": []string{"header"},
		"resource_documentation":   s.issuerURL() + "/connect.md",
	})
}

func (s *Service) handleAuthorizationServerMetadata(w http.ResponseWriter, _ *http.Request) {
	issuer := s.issuerURL()
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                s.appOrigin() + "/oauth/authorize",
		"token_endpoint":                        issuer + "/oauth/token",
		"registration_endpoint":                 issuer + "/oauth/register",
		"revocation_endpoint":                   issuer + "/oauth/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      AllSupportedScopes,
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic", "client_secret_post"},
		"client_id_metadata_document_supported": true,
	})
}

type dcrRequest struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

func (s *Service) handleDCR(w http.ResponseWriter, r *http.Request) {
	var req dcrRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Malformed JSON registration body")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Provide between 1 and 10 redirect_uris")
		return
	}
	for _, uri := range req.RedirectURIs {
		if err := ValidateRedirectURI(uri); err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Redirect URI host is not on Loyal's approved allowlist")
			return
		}
	}
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" && authMethod != "client_secret_basic" && authMethod != "client_secret_post" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported token_endpoint_auth_method")
		return
	}
	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		if u, err := url.Parse(req.RedirectURIs[0]); err == nil && u.Hostname() != "" {
			name = u.Hostname()
		} else {
			name = "External AI Assistant"
		}
	}
	clientID := "loyal_dcr_" + uuid.NewString()
	now := s.nowUTC()
	var secretPlain, secretHash string
	if authMethod != "none" {
		var err error
		secretPlain, err = randomToken(32)
		if err != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate client secret")
			return
		}
		secretHash = sha256Hex(secretPlain)
	}
	client := OAuthClient{
		ClientID:                clientID,
		RegistrationKind:        "dcr",
		ClientName:              name,
		RedirectURIs:            req.RedirectURIs,
		TokenEndpointAuthMethod: authMethod,
		ClientSecretHashSHA256:  secretHash,
		MetadataJSON:            []byte("{}"),
		CreatedAt:               now,
		UpdatedAt:               now,
	}
	if err := s.store.UpsertOAuthClient(r.Context(), client); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to register client")
		return
	}
	resp := map[string]any{
		"client_id":                  client.ClientID,
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"token_endpoint_auth_method": client.TokenEndpointAuthMethod,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"client_id_issued_at":        now.Unix(),
	}
	if secretPlain != "" {
		resp["client_secret"] = secretPlain
		resp["client_secret_expires_at"] = 0
	}
	writeJSON(w, http.StatusCreated, resp)
}

type OAuthApproveRequest struct {
	ClientID            string     `json:"clientId"`
	RedirectURI         string     `json:"redirectUri"`
	CodeChallenge       string     `json:"codeChallenge"`
	CodeChallengeMethod string     `json:"codeChallengeMethod,omitempty"`
	State               string     `json:"state,omitempty"`
	Resource            string     `json:"resource,omitempty"`
	Scopes              []string   `json:"scopes,omitempty"`
	Guardrails          Guardrails `json:"guardrails,omitempty"`
}

type OAuthApproveResponse struct {
	GrantID     string `json:"grantId"`
	RedirectURL string `json:"redirectUrl"`
	ClientName  string `json:"clientName"`
}

// ApproveOAuthAuthorization validates an OAuth 2.1 consent submission from an
// authenticated Loyal user, checks beta access, creates the grant + single-use
// code, and returns the exact client redirect URL.
func (s *Service) ApproveOAuthAuthorization(ctx context.Context, wallet, settingsPDA string, req OAuthApproveRequest) (OAuthApproveResponse, error) {
	if err := s.checkBetaAccess(ctx, wallet); err != nil {
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			WalletAddress: wallet,
			EventKind:     "beta_denied",
			Outcome:       "denied",
			Detail:        map[string]any{"surface": "oauth_authorize", "client_id": req.ClientID},
		})
		return OAuthApproveResponse{}, err
	}
	client, err := s.ResolveClient(ctx, req.ClientID)
	if err != nil {
		return OAuthApproveResponse{}, err
	}
	if !slices.Contains(client.RedirectURIs, req.RedirectURI) {
		return OAuthApproveResponse{}, ErrInvalidRedirectURI
	}
	method := strings.ToUpper(strings.TrimSpace(req.CodeChallengeMethod))
	if method == "" {
		method = "S256"
	}
	if method != "S256" || len(strings.TrimSpace(req.CodeChallenge)) < 32 {
		return OAuthApproveResponse{}, ErrInvalidPKCE
	}
	resource := strings.TrimRight(strings.TrimSpace(req.Resource), "/")
	if resource == "" {
		resource = s.resourceURL()
	}
	if resource != s.resourceURL() {
		return OAuthApproveResponse{}, fmt.Errorf("%w: unsupported resource audience", ErrInvalidClient)
	}

	now := s.nowUTC()
	scopes := NormalizeScopes(req.Scopes)
	guardrails := req.Guardrails
	if guardrails.MaxEntryFeeBps <= 0 {
		guardrails = DefaultGuardrails()
	}

	grant, err := s.store.CreateGrant(ctx, Grant{
		WalletAddress: wallet,
		SettingsPDA:   settingsPDA,
		ClientID:      client.ClientID,
		Name:          client.ClientName,
		Assistant:     InferAssistant(client.ClientID, client.ClientName),
		AuthKind:      "oauth",
		Scopes:        scopes,
		Status:        "active",
		Guardrails:    guardrails,
		LastUsedAt:    now,
		ExpiresAt:     now.Add(MaxGrantLifetime),
		CreatedAt:     now,
		UpdatedAt:     now,
	})
	if err != nil {
		return OAuthApproveResponse{}, err
	}

	codePlain, err := randomToken(32)
	if err != nil {
		return OAuthApproveResponse{}, err
	}
	if err := s.store.CreateAuthCode(ctx, AuthCode{
		CodeHashSHA256: sha256Hex(codePlain),
		GrantID:        grant.ID,
		ClientID:       client.ClientID,
		RedirectURI:    req.RedirectURI,
		CodeChallenge:  strings.TrimSpace(req.CodeChallenge),
		Resource:       resource,
		Scopes:         scopes,
		ExpiresAt:      now.Add(AuthCodeTTL),
		CreatedAt:      now,
	}); err != nil {
		return OAuthApproveResponse{}, err
	}

	gid := grant.ID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: wallet,
		Assistant:     grant.Assistant,
		EventKind:     "oauth_grant",
		Outcome:       "ok",
		Detail:        map[string]any{"client_id": client.ClientID, "scopes": scopes},
	})

	u, err := url.Parse(req.RedirectURI)
	if err != nil {
		return OAuthApproveResponse{}, ErrInvalidRedirectURI
	}
	q := u.Query()
	q.Set("code", codePlain)
	if req.State != "" {
		q.Set("state", req.State)
	}
	u.RawQuery = q.Encode()

	return OAuthApproveResponse{
		GrantID:     grant.ID,
		RedirectURL: u.String(),
		ClientName:  client.ClientName,
	}, nil
}

type tokenRequestParams struct {
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
	RedirectURI  string `json:"redirect_uri"`
	CodeVerifier string `json:"code_verifier"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	Resource     string `json:"resource"`
}

func parseTokenRequest(r *http.Request) (tokenRequestParams, error) {
	var p tokenRequestParams
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&p); err != nil {
			return p, err
		}
	} else {
		if err := r.ParseForm(); err != nil {
			return p, err
		}
		p.GrantType = r.FormValue("grant_type")
		p.Code = r.FormValue("code")
		p.RedirectURI = r.FormValue("redirect_uri")
		p.CodeVerifier = r.FormValue("code_verifier")
		p.ClientID = r.FormValue("client_id")
		p.ClientSecret = r.FormValue("client_secret")
		p.RefreshToken = r.FormValue("refresh_token")
		p.Resource = r.FormValue("resource")
	}
	if basicID, basicSecret, ok := r.BasicAuth(); ok {
		if p.ClientID == "" {
			p.ClientID = basicID
		}
		if p.ClientSecret == "" {
			p.ClientSecret = basicSecret
		}
	}
	return p, nil
}

func verifyPKCES256(verifier, expectedChallenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(expectedChallenge)) == 1
}

func (s *Service) verifyClientSecretIfRequired(client OAuthClient, secret string) bool {
	if client.TokenEndpointAuthMethod == "none" || client.ClientSecretHashSHA256 == "" {
		return true
	}
	if secret == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sha256Hex(secret)), []byte(client.ClientSecretHashSHA256)) == 1
}

func (s *Service) handleToken(w http.ResponseWriter, r *http.Request) {
	p, err := parseTokenRequest(r)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Unable to parse token request")
		return
	}
	switch strings.TrimSpace(p.GrantType) {
	case "authorization_code":
		s.handleAuthCodeExchange(w, r, p)
	case "refresh_token":
		s.handleRefreshTokenExchange(w, r, p)
	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Supported grant_types: authorization_code, refresh_token")
	}
}

func (s *Service) handleAuthCodeExchange(w http.ResponseWriter, r *http.Request, p tokenRequestParams) {
	if p.Code == "" || p.ClientID == "" || p.RedirectURI == "" || p.CodeVerifier == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Missing required authorization_code parameters")
		return
	}
	now := s.nowUTC()
	codeRec, err := s.store.ConsumeAuthCode(r.Context(), sha256Hex(p.Code), now)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid, expired, or already used")
		return
	}
	if codeRec.ClientID != p.ClientID || codeRec.RedirectURI != p.RedirectURI {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Client or redirect_uri mismatch")
		return
	}
	if !verifyPKCES256(p.CodeVerifier, codeRec.CodeChallenge) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE S256 verification failed")
		return
	}
	if p.Resource != "" && strings.TrimRight(p.Resource, "/") != codeRec.Resource {
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "Resource parameter does not match authorized audience")
		return
	}
	client, err := s.ResolveClient(r.Context(), p.ClientID)
	if err != nil || !s.verifyClientSecretIfRequired(client, p.ClientSecret) {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "Client authentication failed")
		return
	}
	grant, err := s.store.GetGrant(r.Context(), codeRec.GrantID)
	if err != nil || !grant.IsActive(now) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Grant is no longer active")
		return
	}
	if err := s.checkBetaAccess(r.Context(), grant.WalletAddress); err != nil {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "Private beta access required")
		return
	}

	accessTok, expiresIn, err := s.mintAccessToken(grant, codeRec.Resource, now)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to sign access token")
		return
	}
	refreshTok, err := s.mintRefreshToken(r.Context(), grant, "", codeRec.Resource, now)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to issue refresh token")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessTok,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": refreshTok,
		"scope":         strings.Join(grant.Scopes, " "),
	})
}

func (s *Service) handleRefreshTokenExchange(w http.ResponseWriter, r *http.Request, p tokenRequestParams) {
	if p.RefreshToken == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Missing refresh_token")
		return
	}
	now := s.nowUTC()
	nextPlain, err := randomToken(32)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to generate refresh token")
		return
	}

	// Pre-populate next with provisional metadata; RotateRefreshToken validates old token first.
	oldHash := sha256Hex(p.RefreshToken)
	// First check via rotation inside store:
	nextRec := RefreshToken{
		TokenHashSHA256: sha256Hex(nextPlain),
		ExpiresAt:       now.Add(IdleGrantLifetime),
		CreatedAt:       now,
	}

	// Look up grant & compute accurate expiry by rotating with a two-step lookup or validating grant first.
	// To keep replay detection strictly atomic, we inspect after RotateRefreshToken, and we preserve
	// FamilyID/GrantID/Resource inside RotateRefreshToken if empty or look up via PGStore.
	// Better: let's look up grant after rotating and clamp expiry cleanly:
	oldRec, err := s.rotateRefreshAtomically(r.Context(), oldHash, nextPlain, now)
	if err != nil {
		if errors.Is(err, ErrRefreshTokenReplay) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Refresh token reuse detected; grant revoked")
			return
		}
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Refresh token is invalid, expired, or revoked")
		return
	}
	_ = nextRec

	grant, err := s.store.GetGrant(r.Context(), oldRec.GrantID)
	if err != nil || !grant.IsActive(now) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Grant expired or revoked")
		return
	}
	if p.ClientID != "" && grant.ClientID != p.ClientID {
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "Client mismatch")
		return
	}
	if err := s.checkBetaAccess(r.Context(), grant.WalletAddress); err != nil {
		writeOAuthError(w, http.StatusForbidden, "access_denied", "Private beta access revoked")
		return
	}
	_ = s.store.TouchGrant(r.Context(), grant.ID, now)

	accessTok, expiresIn, err := s.mintAccessToken(grant, oldRec.Resource, now)
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Failed to sign access token")
		return
	}
	gid := grant.ID
	_ = s.store.AppendAuditEvent(ctxOrBg(r.Context()), AuditEvent{
		GrantID:       &gid,
		WalletAddress: grant.WalletAddress,
		Assistant:     grant.Assistant,
		EventKind:     "oauth_refresh",
		Outcome:       "ok",
	})

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessTok,
		"token_type":    "Bearer",
		"expires_in":    expiresIn,
		"refresh_token": nextPlain,
		"scope":         strings.Join(grant.Scopes, " "),
	})
}

func (s *Service) rotateRefreshAtomically(ctx context.Context, oldHash, nextPlain string, now time.Time) (RefreshToken, error) {
	// We use a sentinel call pattern where RotateRefreshToken populates next's GrantID/FamilyID/Resource
	// from the locked old record if unset—let's ensure both MemoryStore and PGStore inherit them cleanly!
	next := RefreshToken{
		TokenHashSHA256: sha256Hex(nextPlain),
		ExpiresAt:       now.Add(IdleGrantLifetime),
		CreatedAt:       now,
	}
	return s.store.RotateRefreshToken(ctx, oldHash, next, now)
}

func (s *Service) handleRevoke(w http.ResponseWriter, r *http.Request) {
	var token string
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body)
		token = strings.TrimSpace(body.Token)
	} else {
		_ = r.ParseForm()
		token = strings.TrimSpace(r.FormValue("token"))
	}
	if token != "" {
		now := s.nowUTC()
		hash := sha256Hex(token)
		if strings.HasPrefix(token, APIKeyPrefix) {
			if _, grant, err := s.store.LookupAPIKeyByHash(r.Context(), hash); err == nil {
				_, _ = s.store.SetGrantStatus(r.Context(), "", grant.ID, "revoked", now)
			}
		} else {
			_, _ = s.store.RevokeRefreshTokenByHash(r.Context(), hash, now)
		}
	}
	// RFC 7009: revocation returns 200 even if token is unknown.
	w.WriteHeader(http.StatusOK)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

func ctxOrBg(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}
