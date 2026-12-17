package agentkms

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/solana-foundation/solana-go/v2"
)

func TestKMSEd25519SignerSignVerifyAndRejectCorruptedSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}

	corruptSig := false
	var lastTarget, lastAuth string
	kmsMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastTarget = r.Header.Get("X-Amz-Target")
		lastAuth = r.Header.Get("Authorization")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		switch lastTarget {
		case "TrentService.GetPublicKey":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"KeyId":     req["KeyId"],
				"KeySpec":   "ECC_NIST_EDWARDS25519",
				"PublicKey": base64.StdEncoding.EncodeToString(spki),
			})
		case "TrentService.Sign":
			if req["SigningAlgorithm"] != "ED25519_SHA_512" || req["MessageType"] != "RAW" {
				t.Errorf("unexpected Sign params: %+v", req)
			}
			msg, _ := base64.StdEncoding.DecodeString(req["Message"].(string))
			sig := ed25519.Sign(priv, msg)
			if corruptSig {
				sig[0] ^= 0xff
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"KeyId":            req["KeyId"],
				"SigningAlgorithm": "ED25519_SHA_512",
				"Signature":        base64.StdEncoding.EncodeToString(sig),
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer kmsMock.Close()

	signer, err := NewKMSEd25519Signer(KMSConfig{
		Region:   "us-east-1",
		KeyID:    DefaultActiveKey,
		Endpoint: kmsMock.URL,
		Credentials: StaticCredentialsProvider{
			Creds: AWSCredentials{
				AccessKeyID:     "AKIAIOSFODNN7EXAMPLE",
				SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
				SessionToken:    "session-tok-123",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewKMSEd25519Signer: %v", err)
	}

	solPub, err := signer.PublicKey(context.Background())
	if err != nil {
		t.Fatalf("PublicKey: %v", err)
	}
	if solPub != solana.PublicKeyFromBytes(pub) {
		t.Fatalf("pubkey mismatch: got %s", solPub)
	}
	if !strings.HasPrefix(lastAuth, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/") || !strings.Contains(lastAuth, "/us-east-1/kms/aws4_request") {
		t.Fatalf("unexpected SigV4 Authorization header: %s", lastAuth)
	}

	// Build a real Solana transaction where the KMS key is the fee payer / signer
	ix := solana.NewInstruction(
		solana.MustPublicKeyFromBase58("MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr"),
		[]*solana.AccountMeta{{PublicKey: solPub, IsSigner: true}},
		[]byte("loyal-agent-kms-test"),
	)
	tx, err := solana.NewTransaction(
		[]solana.Instruction{ix},
		solana.MustHashFromBase58("4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi"),
		solana.TransactionPayer(solPub),
	)
	if err != nil {
		t.Fatalf("new tx: %v", err)
	}
	if err := signer.SignTransaction(context.Background(), tx); err != nil {
		t.Fatalf("SignTransaction: %v", err)
	}
	msgBytes, _ := tx.Message.MarshalBinary()
	if !ed25519.Verify(pub, msgBytes, tx.Signatures[0][:]) {
		t.Fatal("transaction Ed25519 signature did not verify against KMS public key")
	}

	// Corrupted KMS signature must be rejected locally before returning
	corruptSig = true
	if _, err := signer.SignMessage(context.Background(), msgBytes); err == nil {
		t.Fatal("expected corrupted KMS signature to fail local verification")
	}
}
