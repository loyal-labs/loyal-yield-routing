package telegram

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
)

type keyStatus string

const (
	keyStatusPrimary  keyStatus = "primary"
	keyStatusFallback keyStatus = "fallback"
)

type MessageCipher struct {
	primary   cipher.AEAD
	fallbacks []cipher.AEAD
}

type sealed struct {
	Ciphertext string `json:"ciphertext"`
	IV         string `json:"iv"`
}

func decodeAES256GCM(label, keyBase64 string) ([]byte, cipher.AEAD, error) {
	key, err := base64.StdEncoding.DecodeString(keyBase64)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: not standard base64", label)
	}
	if len(key) != 32 {
		return nil, nil, fmt.Errorf("%s: want 32 bytes, got %d", label, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", label, err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", label, err)
	}
	return key, aead, nil
}

// NewMessageCipher constructs a single-key MessageCipher using the primary key.
func NewMessageCipher(keyBase64 string) (*MessageCipher, error) {
	return NewMessageCipherWithFallbacks(keyBase64)
}

// NewMessageCipherWithFallbacks constructs a MessageCipher that always seals with
// primaryBase64 and opens with primaryBase64 followed by fallbackBase64 in order.
func NewMessageCipherWithFallbacks(primaryBase64 string, fallbackBase64 ...string) (*MessageCipher, error) {
	primaryKey, primaryAEAD, err := decodeAES256GCM("MESSAGE_ENCRYPTION_KEY", primaryBase64)
	if err != nil {
		return nil, err
	}
	seenKeys := [][]byte{primaryKey}
	var fallbacks []cipher.AEAD
	for i, fb := range fallbackBase64 {
		label := "MESSAGE_ENCRYPTION_KEY_PREV"
		if len(fallbackBase64) > 1 {
			label = fmt.Sprintf("MESSAGE_ENCRYPTION_KEY_PREV[%d]", i)
		}
		key, aead, err := decodeAES256GCM(label, fb)
		if err != nil {
			return nil, err
		}
		for _, prev := range seenKeys {
			if subtle.ConstantTimeCompare(prev, key) == 1 {
				return nil, fmt.Errorf("%s: duplicate key", label)
			}
		}
		seenKeys = append(seenKeys, key)
		fallbacks = append(fallbacks, aead)
	}
	return &MessageCipher{primary: primaryAEAD, fallbacks: fallbacks}, nil
}

func (c *MessageCipher) seal(plaintext []byte) sealed {
	iv := make([]byte, c.primary.NonceSize())
	_, _ = rand.Read(iv)
	return sealed{
		Ciphertext: base64.StdEncoding.EncodeToString(c.primary.Seal(nil, iv, plaintext, nil)),
		IV:         base64.StdEncoding.EncodeToString(iv),
	}
}

func (c *MessageCipher) open(s sealed) ([]byte, error) {
	plaintext, _, err := c.openWithKeyStatus(s)
	return plaintext, err
}

func (c *MessageCipher) openWithKeyStatus(s sealed) ([]byte, keyStatus, error) {
	iv, err := base64.StdEncoding.DecodeString(s.IV)
	if err != nil || len(iv) != c.primary.NonceSize() {
		return nil, "", errors.New("decrypt: bad iv")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(s.Ciphertext)
	if err != nil {
		return nil, "", errors.New("decrypt: bad ciphertext encoding")
	}
	if plaintext, err := c.primary.Open(nil, iv, ciphertext, nil); err == nil {
		return plaintext, keyStatusPrimary, nil
	}
	for _, fb := range c.fallbacks {
		if plaintext, err := fb.Open(nil, iv, ciphertext, nil); err == nil {
			return plaintext, keyStatusFallback, nil
		}
	}
	return nil, "", errors.New("decrypt: authentication failed")
}
