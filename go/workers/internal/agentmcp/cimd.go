package agentmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	cimdMaxBodyBytes = 64 << 10 // 64 KiB
	cimdCacheTTL     = 15 * time.Minute
)

// ApprovedRedirectHosts defines the consumer assistant & loopback hosts
// permitted for OAuth 2.1 DCR and CIMD redirect URIs.
var ApprovedRedirectHosts = []string{
	"chatgpt.com",
	"openai.com",
	"claude.ai",
	"claude.com",
	"grok.com",
	"x.ai",
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func isApprovedPublicHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, allowed := range ApprovedRedirectHosts {
		if h == allowed || strings.HasSuffix(h, "."+allowed) {
			return true
		}
	}
	return false
}

// ValidateRedirectURI enforces RFC 8252 loopback rules and Loyal's approved
// consumer assistant host allowlist ("allow-what-registers" on approved hosts).
func ValidateRedirectURI(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ErrInvalidRedirectURI
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Fragment != "" || u.User != nil {
		return ErrInvalidRedirectURI
	}
	hostname := u.Hostname()
	if hostname == "" {
		return ErrInvalidRedirectURI
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		if !isLoopbackHost(hostname) {
			return ErrInvalidRedirectURI
		}
		return nil
	case "https":
		if isLoopbackHost(hostname) || isApprovedPublicHost(hostname) {
			return nil
		}
		return ErrInvalidRedirectURI
	default:
		return ErrInvalidRedirectURI
	}
}

func IsCIMDClientID(clientID string) bool {
	u, err := url.Parse(strings.TrimSpace(clientID))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && u.Hostname() != "" && u.Path != "" && u.Path != "/"
}

func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	// Carrier-grade NAT 100.64.0.0/10
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if cgnat.Contains(addr) {
		return true
	}
	return false
}

// NewSSRFSafeHTTPClient builds an HTTP client whose dialer rejects private,
// loopback, link-local, and cloud metadata IPs after DNS resolution.
func NewSSRFSafeHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 4 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("cimd: dns lookup failed: %w", err)
			}
			for _, ip := range ips {
				if isBlockedIP(ip) {
					return nil, errors.New("cimd: blocked non-public destination IP")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
		TLSHandshakeTimeout: 4 * time.Second,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("cimd: too many redirects")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("cimd: redirect must stay https")
			}
			return nil
		},
	}
}

type cimdDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

type CIMDFetcher struct {
	HTTP *http.Client
	Now  func() time.Time
}

func NewCIMDFetcher(httpClient *http.Client, now func() time.Time) *CIMDFetcher {
	if httpClient == nil {
		httpClient = NewSSRFSafeHTTPClient(5 * time.Second)
	}
	if now == nil {
		now = time.Now
	}
	return &CIMDFetcher{HTTP: httpClient, Now: now}
}

func (f *CIMDFetcher) Fetch(ctx context.Context, clientID string) (OAuthClient, error) {
	u, err := url.Parse(strings.TrimSpace(clientID))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return OAuthClient{}, fmt.Errorf("%w: client_id must be a clean https URL", ErrInvalidClient)
	}
	if net.ParseIP(u.Hostname()) != nil || isLoopbackHost(u.Hostname()) {
		return OAuthClient{}, fmt.Errorf("%w: CIMD host must be a public domain", ErrInvalidClient)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return OAuthClient{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Loyal-Agent-MCP/1.0")

	resp, err := f.HTTP.Do(req)
	if err != nil {
		return OAuthClient{}, fmt.Errorf("%w: failed to fetch CIMD metadata: %v", ErrInvalidClient, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return OAuthClient{}, fmt.Errorf("%w: CIMD metadata returned status %d", ErrInvalidClient, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, cimdMaxBodyBytes+1))
	if err != nil {
		return OAuthClient{}, fmt.Errorf("%w: failed to read CIMD metadata", ErrInvalidClient)
	}
	if len(body) > cimdMaxBodyBytes {
		return OAuthClient{}, fmt.Errorf("%w: CIMD metadata exceeds 64 KiB", ErrInvalidClient)
	}

	var doc cimdDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return OAuthClient{}, fmt.Errorf("%w: invalid CIMD JSON", ErrInvalidClient)
	}
	if doc.ClientID != clientID {
		return OAuthClient{}, fmt.Errorf("%w: CIMD client_id mismatch", ErrInvalidClient)
	}
	if len(doc.RedirectURIs) == 0 {
		return OAuthClient{}, fmt.Errorf("%w: CIMD document missing redirect_uris", ErrInvalidClient)
	}
	for _, uri := range doc.RedirectURIs {
		if err := ValidateRedirectURI(uri); err != nil {
			return OAuthClient{}, err
		}
	}
	authMethod := strings.TrimSpace(doc.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" && authMethod != "client_secret_basic" && authMethod != "client_secret_post" {
		authMethod = "none"
	}
	name := strings.TrimSpace(doc.ClientName)
	if name == "" {
		name = u.Hostname()
	}
	now := f.Now().UTC()
	return OAuthClient{
		ClientID:                clientID,
		RegistrationKind:        "cimd",
		ClientName:              name,
		RedirectURIs:            doc.RedirectURIs,
		TokenEndpointAuthMethod: authMethod,
		MetadataJSON:            body,
		MetadataFetchedAt:       &now,
		CreatedAt:               now,
		UpdatedAt:               now,
	}, nil
}
