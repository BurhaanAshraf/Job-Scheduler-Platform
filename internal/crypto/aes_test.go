package crypto

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCipher_EncryptDecryptRoundTrip(t *testing.T) {
	hexKey := strings.Repeat("ab", KeySize)
	c, err := NewCipherFromHex(hexKey)
	if err != nil {
		t.Fatalf("NewCipherFromHex: %v", err)
	}

	cases := []struct {
		name      string
		plaintext []byte
	}{
		{name: "signing secret", plaintext: []byte("whsec_" + strings.Repeat("12", 32))},
		{name: "short", plaintext: []byte("ok")},
		{name: "empty", plaintext: []byte{}},
		{name: "binary", plaintext: []byte{0x00, 0x01, 0xff, 0xfe, 0x10}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ct, err := c.Encrypt(tc.plaintext)
			if err != nil {
				t.Fatalf("Encrypt: %v", err)
			}
			if len(ct) < 1+12+16 {
				t.Fatalf("ciphertext too short: %d", len(ct))
			}
			if ct[0] != VersionV1 {
				t.Fatalf("version byte = 0x%02x, want 0x%02x", ct[0], VersionV1)
			}

			got, err := c.Decrypt(ct)
			if err != nil {
				t.Fatalf("Decrypt: %v", err)
			}
			if !bytes.Equal(got, tc.plaintext) {
				t.Fatalf("plaintext mismatch: got %x, want %x", got, tc.plaintext)
			}
		})
	}
}

func TestCipher_UniqueNoncePerEncryption(t *testing.T) {
	c, err := NewCipherFromHex(strings.Repeat("cd", KeySize))
	if err != nil {
		t.Fatalf("NewCipherFromHex: %v", err)
	}

	pt := []byte("same-secret-value")
	ct1, err := c.Encrypt(pt)
	if err != nil {
		t.Fatalf("first Encrypt: %v", err)
	}
	ct2, err := c.Encrypt(pt)
	if err != nil {
		t.Fatalf("second Encrypt: %v", err)
	}

	if bytes.Equal(ct1, ct2) {
		t.Fatal("expected distinct ciphertexts due to random nonces")
	}
}

func TestCipher_TamperAndTruncationFail(t *testing.T) {
	c, err := NewCipherFromHex(strings.Repeat("ef", KeySize))
	if err != nil {
		t.Fatalf("NewCipherFromHex: %v", err)
	}

	ct, err := c.Encrypt([]byte("top-secret-webhook-key"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	t.Run("tampered version byte", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		bad[0] = 0x02
		if _, err := c.Decrypt(bad); !errors.Is(err, ErrUnsupportedVersion) {
			t.Fatalf("expected ErrUnsupportedVersion, got %v", err)
		}
	})

	t.Run("tampered nonce", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		bad[1] ^= 0xff
		if _, err := c.Decrypt(bad); !errors.Is(err, ErrDecryptFailed) {
			t.Fatalf("expected ErrDecryptFailed, got %v", err)
		}
	})

	t.Run("tampered ciphertext", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		bad[1+12+2] ^= 0x01
		if _, err := c.Decrypt(bad); !errors.Is(err, ErrDecryptFailed) {
			t.Fatalf("expected ErrDecryptFailed, got %v", err)
		}
	})

	t.Run("tampered auth tag", func(t *testing.T) {
		bad := append([]byte(nil), ct...)
		bad[len(bad)-1] ^= 0x80
		if _, err := c.Decrypt(bad); !errors.Is(err, ErrDecryptFailed) {
			t.Fatalf("expected ErrDecryptFailed, got %v", err)
		}
	})

	t.Run("truncated ciphertext", func(t *testing.T) {
		for _, n := range []int{0, 1, 12, 28} {
			if _, err := c.Decrypt(ct[:n]); !errors.Is(err, ErrCiphertextTooShort) {
				t.Fatalf("len %d: expected ErrCiphertextTooShort, got %v", n, err)
			}
		}
	})

	t.Run("wrong key", func(t *testing.T) {
		other, err := NewCipherFromHex(strings.Repeat("01", KeySize))
		if err != nil {
			t.Fatalf("NewCipherFromHex other: %v", err)
		}
		if _, err := other.Decrypt(ct); !errors.Is(err, ErrDecryptFailed) {
			t.Fatalf("expected ErrDecryptFailed with wrong key, got %v", err)
		}
	})
}

func TestNewCipher_InvalidKey(t *testing.T) {
	if _, err := NewCipher(make([]byte, 16)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("16-byte key: expected ErrInvalidKey, got %v", err)
	}
	if _, err := NewCipherFromHex(""); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("empty hex key: expected ErrInvalidKey, got %v", err)
	}
	if _, err := NewCipherFromHex(strings.Repeat("ab", 31)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("62-char hex key: expected ErrInvalidKey, got %v", err)
	}
	if _, err := NewCipherFromHex(strings.Repeat("zz", 32)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("non-hex key: expected ErrInvalidKey, got %v", err)
	}

	var nilCipher *Cipher
	if _, err := nilCipher.Encrypt([]byte("a")); err == nil {
		t.Fatal("nil cipher Encrypt: expected error")
	}
	if _, err := nilCipher.Decrypt([]byte("a")); err == nil {
		t.Fatal("nil cipher Decrypt: expected error")
	}
}
