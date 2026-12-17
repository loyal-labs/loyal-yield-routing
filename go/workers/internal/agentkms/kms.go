// Package agentkms provides Loyal's isolated AWS KMS Ed25519 co-signer for
// external AI agent Squads policies (strictly separate from the yield-routing
// PolicySigner). It uses AWS SigV4 directly over net/http with zero external
// AWS SDK dependencies.
package agentkms

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/solana-foundation/solana-go/v2"
)

const (
	DefaultRegion     = "us-east-1"
	DefaultActiveKey  = "alias/agent-cosigner-active"
	DefaultNextKey    = "alias/agent-cosigner-next"
	kmsSigningAlg     = "ED25519_SHA_512"
	kmsMessageTypeRaw = "RAW"
	maxSolanaMsgBytes = 4096
)

// CoSigner signs Solana transaction messages on behalf of Loyal's bounded AI
// agent Squads co-signer key.
type CoSigner interface {
	KeyAlias() string
	PublicKey(ctx context.Context) (solana.PublicKey, error)
	SignMessage(ctx context.Context, message []byte) (solana.Signature, error)
	SignTransaction(ctx context.Context, tx *solana.Transaction) error
}

// AWSCredentials holds temporary or static AWS IAM credentials for SigV4.
type AWSCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	Expiration      time.Time
}

type CredentialsProvider interface {
	Credentials(ctx context.Context) (AWSCredentials, error)
}

type StaticCredentialsProvider struct {
	Creds AWSCredentials
}

func (s StaticCredentialsProvider) Credentials(_ context.Context) (AWSCredentials, error) {
	if s.Creds.AccessKeyID == "" || s.Creds.SecretAccessKey == "" {
		return AWSCredentials{}, errors.New("agentkms: empty AWS credentials")
	}
	return s.Creds, nil
}

// EnvOrIMDSv2CredentialsProvider reads AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY
// if set, otherwise fetches temporary IAM role credentials from EC2 IMDSv2
// (the standard auth path on loyal-main EC2).
type EnvOrIMDSv2CredentialsProvider struct {
	IMDSBaseURL string
	HTTP        *http.Client

	mu     sync.Mutex
	cached AWSCredentials
}

func (p *EnvOrIMDSv2CredentialsProvider) Credentials(ctx context.Context) (AWSCredentials, error) {
	if ak := strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID")); ak != "" {
		sk := strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY"))
		if sk != "" {
			return AWSCredentials{
				AccessKeyID:     ak,
				SecretAccessKey: sk,
				SessionToken:    strings.TrimSpace(os.Getenv("AWS_SESSION_TOKEN")),
			}, nil
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cached.AccessKeyID != "" && time.Now().Add(5*time.Minute).Before(p.cached.Expiration) {
		return p.cached, nil
	}

	base := strings.TrimRight(p.IMDSBaseURL, "/")
	if base == "" {
		base = "http://169.254.169.254"
	}
	client := p.HTTP
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}

	tokReq, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/latest/api/token", nil)
	if err != nil {
		return AWSCredentials{}, err
	}
	tokReq.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "300")
	tokRes, err := client.Do(tokReq)
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 token failed: %w", err)
	}
	tokBytes, _ := io.ReadAll(io.LimitReader(tokRes.Body, 4096))
	_ = tokRes.Body.Close()
	if tokRes.StatusCode != http.StatusOK {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 token status %d", tokRes.StatusCode)
	}
	imdsToken := strings.TrimSpace(string(tokBytes))

	roleReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/latest/meta-data/iam/security-credentials/", nil)
	if err != nil {
		return AWSCredentials{}, err
	}
	roleReq.Header.Set("X-aws-ec2-metadata-token", imdsToken)
	roleRes, err := client.Do(roleReq)
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 role lookup failed: %w", err)
	}
	roleBytes, _ := io.ReadAll(io.LimitReader(roleRes.Body, 4096))
	_ = roleRes.Body.Close()
	if roleRes.StatusCode != http.StatusOK {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 role status %d", roleRes.StatusCode)
	}
	roleName := strings.TrimSpace(strings.Split(string(roleBytes), "\n")[0])
	if roleName == "" {
		return AWSCredentials{}, errors.New("agentkms: no IAM role attached to EC2 instance")
	}

	credReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/latest/meta-data/iam/security-credentials/"+url.PathEscape(roleName), nil)
	if err != nil {
		return AWSCredentials{}, err
	}
	credReq.Header.Set("X-aws-ec2-metadata-token", imdsToken)
	credRes, err := client.Do(credReq)
	if err != nil {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 credentials failed: %w", err)
	}
	credBody, _ := io.ReadAll(io.LimitReader(credRes.Body, 16<<10))
	_ = credRes.Body.Close()
	if credRes.StatusCode != http.StatusOK {
		return AWSCredentials{}, fmt.Errorf("agentkms: IMDSv2 credentials status %d", credRes.StatusCode)
	}
	var parsed struct {
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		Token           string `json:"Token"`
		Expiration      string `json:"Expiration"`
	}
	if err := json.Unmarshal(credBody, &parsed); err != nil {
		return AWSCredentials{}, fmt.Errorf("agentkms: parse IMDSv2 credentials: %w", err)
	}
	exp, _ := time.Parse(time.RFC3339, parsed.Expiration)
	if exp.IsZero() {
		exp = time.Now().Add(15 * time.Minute)
	}
	p.cached = AWSCredentials{
		AccessKeyID:     parsed.AccessKeyID,
		SecretAccessKey: parsed.SecretAccessKey,
		SessionToken:    parsed.Token,
		Expiration:      exp,
	}
	return p.cached, nil
}

type KMSConfig struct {
	Region      string
	KeyID       string // KMS key ARN, key ID, or alias/agent-cosigner-active
	Endpoint    string // optional override (tests / VPC endpoint)
	Credentials CredentialsProvider
	HTTP        *http.Client
	Now         func() time.Time
}

// KMSEd25519Signer invokes AWS KMS ECC_NIST_EDWARDS25519 keys with
// ED25519_SHA_512 and verifies every signature locally before returning.
type KMSEd25519Signer struct {
	region   string
	keyID    string
	endpoint string
	creds    CredentialsProvider
	http     *http.Client
	now      func() time.Time

	mu     sync.Mutex
	pubKey ed25519.PublicKey
}

func NewKMSEd25519Signer(cfg KMSConfig) (*KMSEd25519Signer, error) {
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = DefaultRegion
	}
	keyID := strings.TrimSpace(cfg.KeyID)
	if keyID == "" {
		return nil, errors.New("agentkms: KMS KeyID or alias is required")
	}
	endpoint := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		endpoint = fmt.Sprintf("https://kms.%s.amazonaws.com", region)
	}
	creds := cfg.Credentials
	if creds == nil {
		creds = &EnvOrIMDSv2CredentialsProvider{}
	}
	httpClient := cfg.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &KMSEd25519Signer{
		region:   region,
		keyID:    keyID,
		endpoint: endpoint,
		creds:    creds,
		http:     httpClient,
		now:      nowFn,
	}, nil
}

func (k *KMSEd25519Signer) KeyAlias() string { return k.keyID }

func (k *KMSEd25519Signer) PublicKey(ctx context.Context) (solana.PublicKey, error) {
	edPub, err := k.ed25519PublicKey(ctx)
	if err != nil {
		return solana.PublicKey{}, err
	}
	return solana.PublicKeyFromBytes(edPub), nil
}

func (k *KMSEd25519Signer) ed25519PublicKey(ctx context.Context) (ed25519.PublicKey, error) {
	k.mu.Lock()
	cached := k.pubKey
	k.mu.Unlock()
	if len(cached) == ed25519.PublicKeySize {
		return cached, nil
	}

	raw, err := k.callKMS(ctx, "TrentService.GetPublicKey", map[string]any{
		"KeyId": k.keyID,
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		PublicKey string `json:"PublicKey"`
		KeySpec   string `json:"KeySpec"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("agentkms: parse GetPublicKey response: %w", err)
	}
	if resp.KeySpec != "" && resp.KeySpec != "ECC_NIST_EDWARDS25519" {
		return nil, fmt.Errorf("agentkms: unexpected KMS KeySpec %q (want ECC_NIST_EDWARDS25519)", resp.KeySpec)
	}
	derBytes, err := base64.StdEncoding.DecodeString(resp.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("agentkms: decode SPKI public key: %w", err)
	}
	parsed, err := x509.ParsePKIXPublicKey(derBytes)
	if err != nil {
		return nil, fmt.Errorf("agentkms: parse SPKI public key: %w", err)
	}
	edPub, ok := parsed.(ed25519.PublicKey)
	if !ok || len(edPub) != ed25519.PublicKeySize {
		return nil, errors.New("agentkms: KMS public key is not Ed25519")
	}

	k.mu.Lock()
	k.pubKey = edPub
	k.mu.Unlock()
	return edPub, nil
}

func (k *KMSEd25519Signer) SignMessage(ctx context.Context, message []byte) (solana.Signature, error) {
	if len(message) == 0 || len(message) > maxSolanaMsgBytes {
		return solana.Signature{}, fmt.Errorf("agentkms: message length %d out of bounds", len(message))
	}
	edPub, err := k.ed25519PublicKey(ctx)
	if err != nil {
		return solana.Signature{}, err
	}
	raw, err := k.callKMS(ctx, "TrentService.Sign", map[string]any{
		"KeyId":            k.keyID,
		"Message":          base64.StdEncoding.EncodeToString(message),
		"MessageType":      kmsMessageTypeRaw,
		"SigningAlgorithm": kmsSigningAlg,
	})
	if err != nil {
		return solana.Signature{}, err
	}
	var resp struct {
		Signature string `json:"Signature"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return solana.Signature{}, fmt.Errorf("agentkms: parse Sign response: %w", err)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(resp.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return solana.Signature{}, errors.New("agentkms: invalid 64-byte Ed25519 signature from KMS")
	}
	if !ed25519.Verify(edPub, message, sigBytes) {
		return solana.Signature{}, errors.New("agentkms: KMS returned signature that failed local Ed25519 verification")
	}
	return solana.SignatureFromBytes(sigBytes), nil
}

func (k *KMSEd25519Signer) SignTransaction(ctx context.Context, tx *solana.Transaction) error {
	return signSolanaTxWithCoSigner(ctx, k, tx)
}

func (k *KMSEd25519Signer) callKMS(ctx context.Context, target string, payload map[string]any) ([]byte, error) {
	creds, err := k.creds.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.endpoint+"/", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", target)
	signAWSV4(req, body, creds, k.region, "kms", k.now().UTC())

	res, err := k.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agentkms %s: %w", target, err)
	}
	defer res.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return nil, fmt.Errorf("agentkms %s read: %w", target, err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("agentkms %s failed (%d): %s", target, res.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return respBody, nil
}

func signAWSV4(req *http.Request, body []byte, creds AWSCredentials, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256HexBytes(body)

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}

	var canonicalHeaders strings.Builder
	signedNames := []string{"content-type", "host", "x-amz-content-sha256", "x-amz-date"}
	canonicalHeaders.WriteString("content-type:" + strings.TrimSpace(req.Header.Get("Content-Type")) + "\n")
	canonicalHeaders.WriteString("host:" + req.URL.Host + "\n")
	canonicalHeaders.WriteString("x-amz-content-sha256:" + payloadHash + "\n")
	canonicalHeaders.WriteString("x-amz-date:" + amzDate + "\n")
	if creds.SessionToken != "" {
		signedNames = append(signedNames, "x-amz-security-token")
		canonicalHeaders.WriteString("x-amz-security-token:" + strings.TrimSpace(creds.SessionToken) + "\n")
	}
	signedNames = append(signedNames, "x-amz-target")
	canonicalHeaders.WriteString("x-amz-target:" + strings.TrimSpace(req.Header.Get("X-Amz-Target")) + "\n")

	signedHeaders := strings.Join(signedNames, ";")
	canonicalPath := req.URL.Path
	if canonicalPath == "" {
		canonicalPath = "/"
	}
	canonicalReq := strings.Join([]string{
		req.Method,
		canonicalPath,
		req.URL.RawQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256HexBytes([]byte(canonicalReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+creds.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		creds.AccessKeyID, credentialScope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func signSolanaTxWithCoSigner(ctx context.Context, signer CoSigner, tx *solana.Transaction) error {
	if tx == nil {
		return errors.New("agentkms: nil transaction")
	}
	pub, err := signer.PublicKey(ctx)
	if err != nil {
		return err
	}
	signerIdx := -1
	numSigners := int(tx.Message.Header.NumRequiredSignatures)
	for i := 0; i < numSigners && i < len(tx.Message.AccountKeys); i++ {
		if tx.Message.AccountKeys[i] == pub {
			signerIdx = i
			break
		}
	}
	if signerIdx < 0 {
		return fmt.Errorf("agentkms: co-signer %s is not a required signer on transaction", pub.String())
	}
	msgBytes, err := tx.Message.MarshalBinary()
	if err != nil {
		return fmt.Errorf("agentkms: marshal tx message: %w", err)
	}
	sig, err := signer.SignMessage(ctx, msgBytes)
	if err != nil {
		return err
	}
	if len(tx.Signatures) < numSigners {
		padded := make([]solana.Signature, numSigners)
		copy(padded, tx.Signatures)
		tx.Signatures = padded
	}
	tx.Signatures[signerIdx] = sig
	return nil
}

// LocalEd25519Signer is an in-memory Ed25519 CoSigner for unit tests and local
// dry-runs without AWS credentials.
type LocalEd25519Signer struct {
	Alias string
	Priv  ed25519.PrivateKey
}

func NewLocalEd25519Signer(alias string, priv ed25519.PrivateKey) *LocalEd25519Signer {
	if alias == "" {
		alias = "local-dev-cosigner"
	}
	if len(priv) == 0 {
		_, priv, _ = ed25519.GenerateKey(nil)
	}
	return &LocalEd25519Signer{Alias: alias, Priv: priv}
}

func (l *LocalEd25519Signer) KeyAlias() string { return l.Alias }

func (l *LocalEd25519Signer) PublicKey(_ context.Context) (solana.PublicKey, error) {
	pub := l.Priv.Public().(ed25519.PublicKey)
	return solana.PublicKeyFromBytes(pub), nil
}

func (l *LocalEd25519Signer) SignMessage(_ context.Context, message []byte) (solana.Signature, error) {
	if len(message) == 0 || len(message) > maxSolanaMsgBytes {
		return solana.Signature{}, errors.New("agentkms: message length out of bounds")
	}
	sig := ed25519.Sign(l.Priv, message)
	return solana.SignatureFromBytes(sig), nil
}

func (l *LocalEd25519Signer) SignTransaction(ctx context.Context, tx *solana.Transaction) error {
	return signSolanaTxWithCoSigner(ctx, l, tx)
}
