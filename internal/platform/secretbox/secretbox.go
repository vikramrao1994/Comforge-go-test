// Package secretbox encrypts small secrets at rest with AES-256-GCM.
//
// Ciphertexts are: version (1 byte) | key id (4 bytes) | nonce (12) | sealed.
// The key id is derived from the key, so decryption picks the right key from
// a keyring and operators can rotate keys by prepending a new primary key.
package secretbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const version = 1

// ErrDecrypt is returned when a ciphertext cannot be opened by any key.
var ErrDecrypt = errors.New("secretbox: unable to decrypt")

type key struct {
	id   [4]byte
	aead cipher.AEAD
}

// Box encrypts with its primary key and decrypts with any key in its ring.
type Box struct {
	keys []key
}

// New builds a Box from raw 32-byte keys; the first is primary.
func New(keys ...[]byte) (*Box, error) {
	if len(keys) == 0 {
		return nil, errors.New("secretbox: at least one key is required")
	}
	b := &Box{}
	for i, k := range keys {
		if len(k) != 32 {
			return nil, fmt.Errorf("secretbox: key %d must be 32 bytes, got %d", i, len(k))
		}
		block, err := aes.NewCipher(k)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(append([]byte("hookrelay-key-id:"), k...))
		var id [4]byte
		copy(id[:], sum[:4])
		b.keys = append(b.keys, key{id: id, aead: aead})
	}
	return b, nil
}

// ParseKeys decodes a comma-separated list of base64 (std or URL) keys.
func ParseKeys(s string) ([][]byte, error) {
	var out [][]byte
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var k []byte
		var err error
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
			if k, err = enc.DecodeString(part); err == nil {
				break
			}
		}
		if err != nil {
			return nil, errors.New("secretbox: key is not valid base64")
		}
		out = append(out, k)
	}
	return out, nil
}

// Seal encrypts plaintext. aad binds the ciphertext to its context (for
// example "source:42") so ciphertexts cannot be swapped between rows.
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	k := b.keys[0]
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+4+len(nonce)+len(plaintext)+k.aead.Overhead())
	out = append(out, version)
	out = append(out, k.id[:]...)
	out = append(out, nonce...)
	return k.aead.Seal(out, nonce, plaintext, aad), nil
}

// Open decrypts a ciphertext produced by Seal.
func (b *Box) Open(ciphertext, aad []byte) ([]byte, error) {
	if len(ciphertext) < 1+4+12 || ciphertext[0] != version {
		return nil, ErrDecrypt
	}
	id, rest := ciphertext[1:5], ciphertext[5:]
	for _, k := range b.keys {
		if !bytes.Equal(k.id[:], id) {
			continue
		}
		ns := k.aead.NonceSize()
		pt, err := k.aead.Open(nil, rest[:ns], rest[ns:], aad)
		if err != nil {
			return nil, ErrDecrypt
		}
		return pt, nil
	}
	return nil, ErrDecrypt
}
