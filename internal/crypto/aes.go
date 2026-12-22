package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	// KeySize is the required AES-256 key length in bytes.
	KeySize = 32
	// VersionV1 is the leading version byte for AES-256-GCM ciphertexts.
	// Wire format: 0x01 || nonce(12 bytes) || ciphertext || tag(16 bytes).
	VersionV1 byte = 0x01
)

var (
	ErrInvalidKey         = errors.New("encryption key must be 32 bytes (64 hex characters)")
	ErrCiphertextTooShort = errors.New("ciphertext too short")
	ErrUnsupportedVersion = errors.New("unsupported ciphertext version")
	ErrDecryptFailed      = errors.New("decryption failed")
)

// Cipher encrypts and decrypts secrets at rest using AES-256-GCM with a
// versioned envelope (0x01 || nonce || ciphertext || tag).
type Cipher struct {
	aead cipher.AEAD
}

// NewCipher constructs an AES-256-GCM cipher from a 32-byte raw key.
func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != KeySize {
		return nil, ErrInvalidKey
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create GCM: %w", err)
	}

	return &Cipher{aead: aead}, nil
}

// NewCipherFromHex constructs an AES-256-GCM cipher from a 64-character
// hex-encoded 32-byte key.
func NewCipherFromHex(hexKey string) (*Cipher, error) {
	if len(hexKey) != KeySize*2 {
		return nil, ErrInvalidKey
	}

	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != KeySize {
		return nil, ErrInvalidKey
	}
	defer clear(key)

	return NewCipher(key)
}

// Encrypt seals plaintext with a fresh random 12-byte nonce and returns
// 0x01 || nonce || ciphertext || tag.
func (c *Cipher) Encrypt(plaintext []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("cipher is not initialized")
	}

	nonceSize := c.aead.NonceSize()
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+c.aead.Overhead())
	out[0] = VersionV1

	nonce := out[1 : 1+nonceSize]
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}

	return c.aead.Seal(out, nonce, plaintext, nil), nil
}

// Decrypt authenticates and opens a versioned AES-256-GCM ciphertext.
func (c *Cipher) Decrypt(ciphertext []byte) ([]byte, error) {
	if c == nil || c.aead == nil {
		return nil, errors.New("cipher is not initialized")
	}

	nonceSize := c.aead.NonceSize()
	minLen := 1 + nonceSize + c.aead.Overhead()
	if len(ciphertext) < minLen {
		return nil, ErrCiphertextTooShort
	}

	if ciphertext[0] != VersionV1 {
		return nil, fmt.Errorf("%w: 0x%02x", ErrUnsupportedVersion, ciphertext[0])
	}

	nonce := ciphertext[1 : 1+nonceSize]
	sealed := ciphertext[1+nonceSize:]

	plaintext, err := c.aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, ErrDecryptFailed
	}

	return plaintext, nil
}
