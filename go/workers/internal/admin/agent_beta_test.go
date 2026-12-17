package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"testing"
)

func TestGenerateAgentBetaCodeMatchesFormatAndHashes(t *testing.T) {
	pattern := regexp.MustCompile(`^[A-Z0-9]{6}$`)
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		code, hashHex, prefix, err := generateAgentBetaCode()
		if err != nil {
			t.Fatalf("generateAgentBetaCode: %v", err)
		}
		if !pattern.MatchString(code) {
			t.Fatalf("generated code %q does not match ^[A-Z0-9]{6}$", code)
		}
		if prefix != code[:2]+"****" {
			t.Fatalf("prefix = %q, want %q", prefix, code[:2]+"****")
		}
		sum := sha256.Sum256([]byte(code))
		if want := hex.EncodeToString(sum[:]); hashHex != want {
			t.Fatalf("hash = %q, want %q", hashHex, want)
		}
		seen[code] = true
	}
	if len(seen) < 60 {
		t.Fatalf("expected distinct random codes, got %d/64 unique", len(seen))
	}
}

func TestParsePositiveBoundedInt(t *testing.T) {
	if got, ok := parsePositiveBoundedInt("", 5, 1, 50); !ok || got != 5 {
		t.Fatalf("empty fallback = (%d, %v), want (5, true)", got, ok)
	}
	if _, ok := parsePositiveBoundedInt("0", 1, 1, 50); ok {
		t.Fatal("expected 0 to fail min bound")
	}
	if _, ok := parsePositiveBoundedInt("51", 1, 1, 50); ok {
		t.Fatal("expected 51 to fail max bound")
	}
	if got, ok := parsePositiveBoundedInt("10", 1, 1, 50); !ok || got != 10 {
		t.Fatalf("valid int = (%d, %v), want (10, true)", got, ok)
	}
}
