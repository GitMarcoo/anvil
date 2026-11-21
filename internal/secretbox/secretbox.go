// Package secretbox encrypts stored credentials with AES-256-GCM. The key is
// kept outside the database (a key file or an environment variable), so a
// copy of the database alone reveals nothing.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const keyLength = 32

type Box struct {
	aead cipher.AEAD
}

func New(key []byte) (*Box, error) {
	if len(key) != keyLength {
		return nil, fmt.Errorf("master key must be %d bytes, got %d", keyLength, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext. additional binds the ciphertext to its owner (for
// example a connection id), so it can't be moved to another row.
func (b *Box) Seal(plaintext string, additional string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), []byte(additional))
	return "v1:" + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (b *Box) Open(ciphertext string, additional string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	encoded, ok := strings.CutPrefix(ciphertext, "v1:")
	if !ok {
		return "", errors.New("unknown secret format")
	}
	raw, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	if len(raw) < b.aead.NonceSize() {
		return "", errors.New("secret is truncated")
	}
	plain, err := b.aead.Open(nil, raw[:b.aead.NonceSize()], raw[b.aead.NonceSize():], []byte(additional))
	if err != nil {
		return "", errors.New("decrypt secret: wrong master key or damaged data")
	}
	return string(plain), nil
}

func decodeKey(text string) ([]byte, error) {
	text = strings.TrimSpace(text)
	for _, decode := range []func(string) ([]byte, error){base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString, base64.RawURLEncoding.DecodeString} {
		if key, err := decode(text); err == nil && len(key) == keyLength {
			return key, nil
		}
	}
	return nil, fmt.Errorf("master key must be %d random bytes, base64-encoded (for example: head -c 32 /dev/urandom | base64)", keyLength)
}

// Load returns the master key from envValue (ANVIL_MASTER_KEY) or the key
// file. When neither exists and create is true it writes a new key file with
// mode 0600. created reports whether that happened.
func Load(envValue string, path string, create bool) (box *Box, created bool, err error) {
	if strings.TrimSpace(envValue) != "" {
		key, err := decodeKey(envValue)
		if err != nil {
			return nil, false, fmt.Errorf("ANVIL_MASTER_KEY: %w", err)
		}
		box, err := New(key)
		return box, false, err
	}
	data, err := os.ReadFile(path)
	if err == nil {
		key, err := decodeKey(string(data))
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
		box, err := New(key)
		return box, false, err
	}
	if !errors.Is(err, os.ErrNotExist) || !create {
		return nil, false, fmt.Errorf("read master key %s: %w", path, err)
	}
	key := make([]byte, keyLength)
	if _, err := rand.Read(key); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, fmt.Errorf("create master key directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("create master key %s: %w", path, err)
	}
	if _, err := file.WriteString(base64.StdEncoding.EncodeToString(key) + "\n"); err != nil {
		file.Close()
		return nil, false, err
	}
	if err := file.Close(); err != nil {
		return nil, false, err
	}
	box, err = New(key)
	return box, true, err
}
