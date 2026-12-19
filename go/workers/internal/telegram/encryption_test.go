package telegram

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func testKeyBase64(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

func TestNewMessageCipherWithFallbacksValidation(t *testing.T) {
	k1 := testKeyBase64(t)
	k2 := testKeyBase64(t)

	if _, err := NewMessageCipherWithFallbacks("not-base64!!!"); err == nil {
		t.Fatal("expected error for invalid base64 primary key")
	}
	shortKey := base64.StdEncoding.EncodeToString(make([]byte, 16))
	if _, err := NewMessageCipherWithFallbacks(shortKey); err == nil {
		t.Fatal("expected error for short primary key")
	}
	if _, err := NewMessageCipherWithFallbacks(k1, shortKey); err == nil {
		t.Fatal("expected error for short fallback key")
	}
	if _, err := NewMessageCipherWithFallbacks(k1, ""); err == nil {
		t.Fatal("expected error for empty fallback key")
	}
	if _, err := NewMessageCipherWithFallbacks(k1, k1); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate key error for primary==fallback, got %v", err)
	}
	if _, err := NewMessageCipherWithFallbacks(k1, k2, k2); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate key error for duplicate fallback, got %v", err)
	}
}

func TestDualKeyDecryptAndPrimarySeal(t *testing.T) {
	oldKey := testKeyBase64(t)
	newKey := testKeyBase64(t)
	thirdKey := testKeyBase64(t)

	oldCipher, err := NewMessageCipher(oldKey)
	if err != nil {
		t.Fatalf("oldCipher: %v", err)
	}
	newSingleCipher, err := NewMessageCipher(newKey)
	if err != nil {
		t.Fatalf("newSingleCipher: %v", err)
	}
	dualCipher, err := NewMessageCipherWithFallbacks(newKey, oldKey)
	if err != nil {
		t.Fatalf("dualCipher: %v", err)
	}
	thirdCipher, err := NewMessageCipher(thirdKey)
	if err != nil {
		t.Fatalf("thirdCipher: %v", err)
	}

	oldPlaintext := []byte(`{"type":"text","text":"before rotation"}`)
	oldBox := oldCipher.seal(oldPlaintext)

	// Single-key cipher with only the new key must fail on old ciphertext.
	if _, err := newSingleCipher.open(oldBox); err == nil {
		t.Fatal("expected single-key new cipher to fail opening old ciphertext")
	}

	// Dual-key cipher decrypts old ciphertext and reports fallback status.
	got, status, err := dualCipher.openWithKeyStatus(oldBox)
	if err != nil {
		t.Fatalf("dualCipher.openWithKeyStatus(oldBox): %v", err)
	}
	if status != keyStatusFallback {
		t.Fatalf("expected keyStatusFallback, got %q", status)
	}
	if string(got) != string(oldPlaintext) {
		t.Fatalf("plaintext mismatch: got %q, want %q", got, oldPlaintext)
	}
	gotOpen, err := dualCipher.open(oldBox)
	if err != nil || string(gotOpen) != string(oldPlaintext) {
		t.Fatalf("dualCipher.open(oldBox) = (%q, %v), want %q", gotOpen, err, oldPlaintext)
	}

	// Dual-key cipher always seals with the primary key.
	newPlaintext := []byte(`{"type":"text","text":"after rotation"}`)
	newBox := dualCipher.seal(newPlaintext)

	if _, err := oldCipher.open(newBox); err == nil {
		t.Fatal("expected old cipher to fail opening newly sealed ciphertext")
	}
	gotNew, err := newSingleCipher.open(newBox)
	if err != nil || string(gotNew) != string(newPlaintext) {
		t.Fatalf("newSingleCipher.open(newBox) = (%q, %v), want %q", gotNew, err, newPlaintext)
	}
	gotDualNew, statusNew, err := dualCipher.openWithKeyStatus(newBox)
	if err != nil || statusNew != keyStatusPrimary || string(gotDualNew) != string(newPlaintext) {
		t.Fatalf("dualCipher.openWithKeyStatus(newBox) = (%q, %q, %v)", gotDualNew, statusNew, err)
	}

	// Ciphertext from an unrelated key must fail closed.
	unknownBox := thirdCipher.seal([]byte("unknown"))
	if _, _, err := dualCipher.openWithKeyStatus(unknownBox); err == nil {
		t.Fatal("expected unknown-key ciphertext to fail")
	}
}
