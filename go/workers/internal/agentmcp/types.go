package agentmcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"
)

const (
	ScopeRead            = "read"
	ScopeInternalWrite   = "internal:write"
	ScopeWithdrawApprove = "withdraw:approve"
	ScopeWithdrawAuto    = "withdraw:auto"
	ScopeWeb3Swap        = "web3:swap"
	ScopeWeb3Sign        = "web3:sign"

	AccessTokenTTL         = 15 * time.Minute
	MaxGrantLifetime       = 30 * 24 * time.Hour
	IdleGrantLifetime      = 14 * 24 * time.Hour
	AuthCodeTTL            = 5 * time.Minute
	PairingTTL             = 10 * time.Minute
	PairingMinPollInterval = 3 * time.Second

	APIKeyPrefix = "loyal_ak_"
)

var AllSupportedScopes = []string{
	ScopeRead,
	ScopeInternalWrite,
	ScopeWithdrawApprove,
	ScopeWithdrawAuto,
	ScopeWeb3Swap,
	ScopeWeb3Sign,
}

var (
	ErrNotFound            = errors.New("agentmcp: not found")
	ErrAlreadyConsumed     = errors.New("agentmcp: already consumed")
	ErrExpired             = errors.New("agentmcp: expired")
	ErrRefreshTokenReplay  = errors.New("agentmcp: refresh token replay detected")
	ErrBetaAccessRequired  = errors.New("agentmcp: private beta invite required")
	ErrGrantInactive       = errors.New("agentmcp: agent grant is paused or revoked")
	ErrInsufficientScope   = errors.New("agentmcp: insufficient scope")
	ErrInvalidRedirectURI  = errors.New("agentmcp: redirect_uri not allowed")
	ErrInvalidClient       = errors.New("agentmcp: invalid client")
	ErrInvalidPKCE         = errors.New("agentmcp: invalid PKCE verifier")
	ErrSlowDown            = errors.New("agentmcp: slow down")
)

type GateMode string

const (
	GateModeInviteOnly GateMode = "invite_only"
	GateModeOpen       GateMode = "open"
)

func ParseGateMode(raw string) (GateMode, error) {
	switch m := GateMode(strings.ToLower(strings.TrimSpace(raw))); m {
	case "", GateModeInviteOnly:
		return GateModeInviteOnly, nil
	case GateModeOpen:
		return GateModeOpen, nil
	default:
		return "", errors.New("AGENT_BETA_GATE_MODE: want invite_only or open")
	}
}

type BetaChecker interface {
	IsAdmitted(ctx context.Context, wallet string) (bool, error)
}

type BetaCheckerFunc func(ctx context.Context, wallet string) (bool, error)

func (f BetaCheckerFunc) IsAdmitted(ctx context.Context, wallet string) (bool, error) {
	return f(ctx, wallet)
}

type TrustedDestination struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Address     string `json:"address"`
	Network     string `json:"network"`
	PerTxCapUSD int    `json:"perTxCapUsd"`
	DailyCapUSD int    `json:"dailyCapUsd"`
}

type Guardrails struct {
	MaxEntryFeeBps      int                  `json:"maxEntryFeeBps,omitempty"`
	ReversalCooldownSec int                  `json:"reversalCooldownSec,omitempty"`
	DailyInternalCapUSD int                  `json:"dailyInternalCapUsd,omitempty"`
	OpenCapEnabled      bool                 `json:"openCapEnabled,omitempty"`
	OpenPerTxCapUSD     int                  `json:"openPerTxCapUsd,omitempty"`
	OpenDailyCapUSD     int                  `json:"openDailyCapUsd,omitempty"`
	TrustedDestinations []TrustedDestination `json:"trustedDestinations,omitempty"`
}

func DefaultGuardrails() Guardrails {
	return Guardrails{
		MaxEntryFeeBps:      25,
		ReversalCooldownSec: 24 * 3600,
		DailyInternalCapUSD: 10000,
	}
}

type OAuthClient struct {
	ClientID                string
	RegistrationKind        string // cimd | dcr | static
	ClientName              string
	RedirectURIs            []string
	TokenEndpointAuthMethod string // none | client_secret_basic | client_secret_post
	ClientSecretHashSHA256  string
	MetadataJSON            []byte
	MetadataFetchedAt       *time.Time
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

type Grant struct {
	ID            string     `json:"id"`
	UserID        *string    `json:"userId,omitempty"`
	WalletAddress string     `json:"walletAddress"`
	SettingsPDA   string     `json:"settingsPda"`
	ClientID      string     `json:"clientId"`
	Name          string     `json:"name"`
	Assistant     string     `json:"assistant"`
	AuthKind      string     `json:"authKind"` // oauth | api_key | device_pair
	Scopes        []string   `json:"scopes"`
	Status        string     `json:"status"` // active | paused | revoked
	Guardrails    Guardrails `json:"guardrails"`
	LastUsedAt    time.Time  `json:"lastUsedAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	RevokedAt     *time.Time `json:"revokedAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
}

func (g Grant) HasScope(scope string) bool {
	return slices.Contains(g.Scopes, scope)
}

func (g Grant) IsActive(now time.Time) bool {
	if g.Status != "active" || g.RevokedAt != nil {
		return false
	}
	if !now.Before(g.ExpiresAt) {
		return false
	}
	if now.Sub(g.LastUsedAt) > IdleGrantLifetime {
		return false
	}
	return true
}

type AuthCode struct {
	CodeHashSHA256 string
	GrantID        string
	ClientID       string
	RedirectURI    string
	CodeChallenge  string
	Resource       string
	Scopes         []string
	ExpiresAt      time.Time
	ConsumedAt     *time.Time
	CreatedAt      time.Time
}

type RefreshToken struct {
	TokenHashSHA256 string
	GrantID         string
	FamilyID        string
	Resource        string
	ExpiresAt       time.Time
	RotatedAt       *time.Time
	RevokedAt       *time.Time
	CreatedAt       time.Time
}

type APIKey struct {
	ID            string     `json:"id"`
	GrantID       string     `json:"grantId"`
	KeyPrefix     string     `json:"keyPrefix"`
	KeyHashSHA256 string     `json:"-"`
	LastUsedAt    time.Time  `json:"lastUsedAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	RevokedAt     *time.Time `json:"revokedAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

type PairingSession struct {
	ID                   string    `json:"id"`
	DeviceCodeHashSHA256 string    `json:"-"`
	UserCode             string    `json:"userCode"`
	AgentName            string    `json:"agentName"`
	RequestedScopes      []string  `json:"requestedScopes"`
	Status               string    `json:"status"` // pending | approved | denied | consumed | expired
	GrantID              *string   `json:"grantId,omitempty"`
	ApprovedByWallet     *string   `json:"approvedByWallet,omitempty"`
	ExpiresAt            time.Time `json:"expiresAt"`
	LastPolledAt         *time.Time `json:"lastPolledAt,omitempty"`
	CreatedAt            time.Time `json:"createdAt"`
}

type AuditEvent struct {
	ID            string         `json:"id"`
	GrantID       *string        `json:"grantId,omitempty"`
	WalletAddress string         `json:"walletAddress"`
	Assistant     string         `json:"assistant"`
	EventKind     string         `json:"eventKind"`
	ToolName      string         `json:"toolName,omitempty"`
	Outcome       string         `json:"outcome"`
	Detail        map[string]any `json:"detail,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
}

type AuthContext struct {
	Grant         Grant
	WalletAddress string
	SettingsPDA   string
	AuthMethod    string // oauth_jwt | api_key
	APIKeyID      string
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

const userCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func randomUserCode() (string, error) {
	maxIdx := big.NewInt(int64(len(userCodeAlphabet)))
	out := make([]byte, 9)
	for i := 0; i < 9; i++ {
		if i == 4 {
			out[i] = '-'
			continue
		}
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		out[i] = userCodeAlphabet[n.Int64()]
	}
	return string(out), nil
}

func NormalizeScopes(raw []string) []string {
	seen := map[string]bool{ScopeRead: true}
	out := []string{ScopeRead}
	for _, s := range raw {
		for _, tok := range strings.Fields(s) {
			tok = strings.TrimSpace(tok)
			if tok == "" || seen[tok] {
				continue
			}
			if slices.Contains(AllSupportedScopes, tok) {
				seen[tok] = true
				out = append(out, tok)
			}
		}
	}
	return out
}

func NormalizeUserCode(raw string) string {
	clean := strings.ToUpper(strings.TrimSpace(raw))
	clean = strings.ReplaceAll(clean, "-", "")
	clean = strings.ReplaceAll(clean, " ", "")
	if len(clean) == 8 {
		return clean[:4] + "-" + clean[4:]
	}
	return strings.ToUpper(strings.TrimSpace(raw))
}

func InferAssistant(clientID, name string) string {
	combined := strings.ToLower(clientID + " " + name)
	switch {
	case strings.Contains(combined, "chatgpt") || strings.Contains(combined, "openai"):
		return "chatgpt"
	case strings.Contains(combined, "claude") || strings.Contains(combined, "anthropic"):
		return "claude"
	case strings.Contains(combined, "grok") || strings.Contains(combined, "x.ai"):
		return "grok"
	case strings.Contains(combined, "dot"):
		return "dot"
	default:
		return "other"
	}
}
