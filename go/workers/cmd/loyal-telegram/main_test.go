package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func writeCredentialFile(t *testing.T, dir, name, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
		t.Fatalf("write credential %s: %v", name, err)
	}
}

func randomKeyBase64(t *testing.T) string {
	t.Helper()
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func TestLoadMessageCipherWithOptionalPrev(t *testing.T) {
	primary := randomKeyBase64(t)
	prev := randomKeyBase64(t)

	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)

	// Missing primary fails closed.
	if _, err := loadMessageCipher(); err == nil {
		t.Fatal("expected error when MESSAGE_ENCRYPTION_KEY is missing")
	}

	// Primary alone succeeds.
	writeCredentialFile(t, dir, "MESSAGE_ENCRYPTION_KEY", primary)
	if _, err := loadMessageCipher(); err != nil {
		t.Fatalf("primary only failed: %v", err)
	}

	// Primary + distinct prev succeeds.
	writeCredentialFile(t, dir, "MESSAGE_ENCRYPTION_KEY_PREV", prev)
	if _, err := loadMessageCipher(); err != nil {
		t.Fatalf("primary + prev failed: %v", err)
	}

	// Primary == prev is rejected.
	writeCredentialFile(t, dir, "MESSAGE_ENCRYPTION_KEY_PREV", primary)
	if _, err := loadMessageCipher(); err == nil {
		t.Fatal("expected duplicate key error when MESSAGE_ENCRYPTION_KEY_PREV equals MESSAGE_ENCRYPTION_KEY")
	}
}

func TestParseReencryptFlags(t *testing.T) {
	var errOut bytes.Buffer

	batch, dry, err := parseReencryptFlags(nil, &errOut)
	if err != nil {
		t.Fatalf("default flags failed: %v", err)
	}
	if batch != 500 || dry {
		t.Fatalf("got (%d, %v), want (500, false)", batch, dry)
	}

	batch, dry, err = parseReencryptFlags([]string{"--batch-size", "125", "--dry-run"}, &errOut)
	if err != nil {
		t.Fatalf("custom flags failed: %v", err)
	}
	if batch != 125 || !dry {
		t.Fatalf("got (%d, %v), want (125, true)", batch, dry)
	}

	if _, _, err := parseReencryptFlags([]string{"--batch-size", "0"}, &errOut); err == nil {
		t.Fatal("expected error for --batch-size 0")
	}
	if _, _, err := parseReencryptFlags([]string{"extra-arg"}, &errOut); err == nil {
		t.Fatal("expected error for unexpected positional arg")
	}
}
