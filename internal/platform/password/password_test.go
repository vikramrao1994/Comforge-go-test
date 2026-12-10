package password

import (
	"errors"
	"strings"
	"testing"
)

func TestHashVerify(t *testing.T) {
	h, err := Hash("correct horse battery staple", Fast)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$") {
		t.Errorf("unexpected encoding %q", h)
	}
	if err := Verify("correct horse battery staple", h); err != nil {
		t.Errorf("correct password rejected: %v", err)
	}
	if err := Verify("wrong", h); !errors.Is(err, ErrMismatch) {
		t.Errorf("wrong password: %v", err)
	}
	h2, _ := Hash("correct horse battery staple", Fast)
	if h == h2 {
		t.Error("hashes must be salted")
	}
	if Verify("x", "$2a$10$bcrypt") == nil {
		t.Error("foreign hash format accepted")
	}
}

func TestValidate(t *testing.T) {
	if Validate("short") == nil || Validate(strings.Repeat("a", 300)) == nil {
		t.Error("invalid password accepted")
	}
	if err := Validate("twelve chars"); err != nil {
		t.Error(err)
	}
}
