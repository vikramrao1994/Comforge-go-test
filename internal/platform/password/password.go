// Package password hashes passwords with Argon2id (RFC 9106) and encodes
// them in the PHC string format.
package password

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Params are Argon2id cost parameters.
type Params struct {
	Memory      uint32 // KiB
	Iterations  uint32
	Parallelism uint8
}

// Default follows the RFC 9106 second recommended option (64 MiB, t=3).
var Default = Params{Memory: 64 * 1024, Iterations: 3, Parallelism: 2}

// Fast is for tests only.
var Fast = Params{Memory: 1024, Iterations: 1, Parallelism: 1}

// ErrMismatch is returned when a password does not match its hash.
var ErrMismatch = errors.New("password mismatch")

// MinLength is the minimum accepted password length.
const MinLength = 12

// Validate enforces basic password requirements.
func Validate(pw string) error {
	n := utf8.RuneCountInString(pw)
	if n < MinLength {
		return fmt.Errorf("password must be at least %d characters", MinLength)
	}
	if len(pw) > 256 {
		return errors.New("password must be at most 256 bytes")
	}
	return nil
}

// Hash returns a PHC-formatted Argon2id hash of pw.
func Hash(pw string, p Params) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, p.Iterations, p.Memory, p.Parallelism, 32)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.Memory, p.Iterations, p.Parallelism, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// Verify checks pw against a hash produced by Hash in constant time.
func Verify(pw, encoded string) error {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return errors.New("unsupported hash format")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return errors.New("unsupported argon2 version")
	}
	var p Params
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.Memory, &p.Iterations, &p.Parallelism); err != nil {
		return errors.New("invalid argon2 parameters")
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[4])
	if err != nil {
		return errors.New("invalid salt")
	}
	want, err := enc.DecodeString(parts[5])
	if err != nil {
		return errors.New("invalid hash")
	}
	got := argon2.IDKey([]byte(pw), salt, p.Iterations, p.Memory, p.Parallelism, uint32(len(want)))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrMismatch
	}
	return nil
}

// dummyHash lets callers spend equal time when a user does not exist.
var dummyHash = sync.OnceValue(func() string {
	h, _ := Hash("hookrelay-timing-equalizer", Default)
	return h
})

// VerifyDummy burns the same CPU as a real verification. Call it when the
// user lookup fails to avoid leaking which emails exist.
func VerifyDummy(pw string) { _ = Verify(pw, dummyHash()) }
