package secretbox

import (
	"bytes"
	"errors"
	"testing"
)

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func TestSealOpen(t *testing.T) {
	box, err := New(testKey(1))
	if err != nil {
		t.Fatal(err)
	}
	ct, err := box.Seal([]byte("whsec_abc"), []byte("purpose"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("whsec_abc")) {
		t.Fatal("ciphertext contains plaintext")
	}
	pt, err := box.Open(ct, []byte("purpose"))
	if err != nil || string(pt) != "whsec_abc" {
		t.Fatalf("Open = %q, %v", pt, err)
	}
	if _, err := box.Open(ct, []byte("other")); !errors.Is(err, ErrDecrypt) {
		t.Error("ciphertext opened with the wrong associated data")
	}
	ct[len(ct)-1] ^= 1
	if _, err := box.Open(ct, []byte("purpose")); !errors.Is(err, ErrDecrypt) {
		t.Error("tampered ciphertext opened")
	}
}

func TestKeyRotation(t *testing.T) {
	old, _ := New(testKey(1))
	ct, _ := old.Seal([]byte("secret"), nil)
	rotated, _ := New(testKey(2), testKey(1)) // new primary, old key retained
	if pt, err := rotated.Open(ct, nil); err != nil || string(pt) != "secret" {
		t.Fatalf("old ciphertext not readable after rotation: %v", err)
	}
	ct2, _ := rotated.Seal([]byte("secret"), nil)
	if _, err := old.Open(ct2, nil); err == nil {
		t.Fatal("new ciphertext should use the new primary key")
	}
}

func TestParseKeys(t *testing.T) {
	keys, err := ParseKeys("AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=, AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI")
	if err != nil || len(keys) != 2 || len(keys[0]) != 32 || len(keys[1]) != 32 {
		t.Fatalf("ParseKeys = %d keys, %v", len(keys), err)
	}
	if _, err := New([]byte("short")); err == nil {
		t.Error("short key accepted")
	}
}
