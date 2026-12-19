package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/telegram"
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

	errOut.Reset()
	if _, _, err := parseReencryptFlags([]string{"--bogus"}, &errOut); err == nil {
		t.Fatal("expected error for unknown flag")
	} else if errOut.Len() != 0 {
		t.Fatalf("expected parseReencryptFlags not to pre-print flag parse error (would duplicate main stderr), got %q", errOut.String())
	}

	errOut.Reset()
	if _, _, err := parseReencryptFlags([]string{"--help"}, &errOut); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp, got %v", err)
	} else if !strings.Contains(errOut.String(), "Usage of reencrypt-messages:") {
		t.Fatalf("expected usage text once on --help, got %q", errOut.String())
	}
}

func TestEmitReencryptReport(t *testing.T) {
	var out bytes.Buffer
	dbErr := errors.New("update bot_messages: read-only")
	err := emitReencryptReport(&out, telegram.ReencryptReport{Scanned: 1, AlreadyPrimary: 1}, dbErr)
	if !errors.Is(err, dbErr) {
		t.Fatalf("got err %v, want %v", err, dbErr)
	}
	if out.Len() != 0 {
		t.Fatalf("expected no JSON summary on fatal DB error, got %q", out.String())
	}

	undecryptableErr := fmt.Errorf("reencrypt-messages: 1 %w", telegram.ErrUndecryptableMessages)
	err = emitReencryptReport(&out, telegram.ReencryptReport{Scanned: 2, Reencrypted: 1, Failed: 1}, undecryptableErr)
	if !errors.Is(err, telegram.ErrUndecryptableMessages) {
		t.Fatalf("got err %v, want ErrUndecryptableMessages", err)
	}
	if !strings.Contains(out.String(), `"failed":1`) {
		t.Fatalf("expected JSON summary on completed scan with undecryptable rows, got %q", out.String())
	}
}
