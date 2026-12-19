package backyard

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type Credentials struct {
	key      ed25519.PrivateKey
	delegate publicKey
}

// DelegatePublicKey returns the configured delegated executor public key
// verified against these credentials, or empty if unconfigured.
func (c Credentials) DelegatePublicKey() string {
	if c.delegate == (publicKey{}) {
		return ""
	}
	return encodeBase58(c.delegate[:])
}

func (c Credentials) signer() (ed25519.PrivateKey, error) {
	if len(c.key) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("Backyard signing capability is not configured")
	}
	key := ed25519.NewKeyFromSeed(c.key.Seed())
	if !key.Public().(ed25519.PublicKey).Equal(c.key.Public()) {
		return nil, fmt.Errorf("Backyard signing capability public half does not match seed")
	}
	if err := validateDelegateKey(c.delegate); err != nil {
		return nil, err
	}
	if publicKeyFromBytes(key.Public().(ed25519.PublicKey)) != c.delegate {
		return nil, fmt.Errorf("Backyard signing capability does not match the pinned delegated executor")
	}
	return key, nil
}

// ParseCredentials validates signing material against BACKYARD_DELEGATE_PUBLIC_KEY,
// failing closed if the expected delegate is missing, compromised, or mismatched.
// Errors omit all secret data.
func ParseCredentials(material string) (Credentials, error) {
	return ParseCredentialsForDelegate(material, os.Getenv(BackyardDelegateEnv))
}

// ParseCredentialsForDelegate accepts a JSON byte array, hexadecimal bytes, or
// base58 bytes representing a 32-byte seed or 64-byte Solana secret key and
// binds it to expectedDelegate. It fails closed if expectedDelegate is missing,
// malformed, compromised, or does not match material's derived public key.
func ParseCredentialsForDelegate(material, expectedDelegate string) (Credentials, error) {
	expected, err := parseDelegateKey(expectedDelegate)
	if err != nil {
		return Credentials{}, err
	}
	key, err := decodeSolanaKeypairMaterial(material)
	if err != nil {
		return Credentials{}, fmt.Errorf("invalid Backyard signing configuration")
	}
	key, err = (Credentials{key: key, delegate: expected}).signer()
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{key: key, delegate: expected}, nil
}

func decodeSolanaKeypairMaterial(value string) (ed25519.PrivateKey, error) {
	value = strings.TrimSpace(value)
	var raw []byte
	var err error
	switch {
	case strings.HasPrefix(value, "["):
		var bytes []uint8
		if err = json.Unmarshal([]byte(value), &bytes); err != nil {
			return nil, err
		}
		raw = bytes
	case isHexKeyMaterial(value):
		value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
		raw, err = hex.DecodeString(value)
	default:
		raw, err = decodeBase58(value)
	}
	if err != nil {
		return nil, err
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		key := ed25519.PrivateKey(append([]byte(nil), raw...))
		derived := ed25519.NewKeyFromSeed(key.Seed())
		if !derived.Public().(ed25519.PublicKey).Equal(key.Public()) {
			return nil, fmt.Errorf("secret key public half does not match seed")
		}
		return key, nil
	default:
		return nil, fmt.Errorf("invalid keypair length")
	}
}

func isHexKeyMaterial(value string) bool {
	value = strings.TrimPrefix(strings.TrimPrefix(value, "0x"), "0X")
	if value == "" || len(value)%2 != 0 {
		return false
	}
	for _, char := range value {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}
