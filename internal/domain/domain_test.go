package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDestinationInputValidation(t *testing.T) {
	valid := func() DestinationInput {
		return DestinationInput{Name: "Orders", URL: "https://example.com/hook"}
	}
	in := valid()
	if err := in.Normalize(); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if in.Timeout != 10*time.Second || in.Retry != DefaultRetryPolicy || in.MaxInFlight != 4 {
		t.Errorf("defaults not applied: %+v", in)
	}
	cases := map[string]func(*DestinationInput){
		"empty name":       func(d *DestinationInput) { d.Name = " " },
		"ftp scheme":       func(d *DestinationInput) { d.URL = "ftp://example.com" },
		"relative url":     func(d *DestinationInput) { d.URL = "/hook" },
		"credentials":      func(d *DestinationInput) { d.URL = "https://user:pw@example.com" },
		"timeout too long": func(d *DestinationInput) { d.Timeout = 2 * time.Minute },
		"reserved header":  func(d *DestinationInput) { d.Headers = []Header{{Name: "Host", Value: "x"}} },
		"own header":       func(d *DestinationInput) { d.Headers = []Header{{Name: "X-HookRelay-Signature", Value: "x"}} },
		"header injection": func(d *DestinationInput) { d.Headers = []Header{{Name: "X-A", Value: "a\r\nX-B: b"}} },
		"bad header name":  func(d *DestinationInput) { d.Headers = []Header{{Name: "X A", Value: "a"}} },
		"duplicate header": func(d *DestinationInput) { d.Headers = []Header{{Name: "x-a", Value: "1"}, {Name: "X-A", Value: "2"}} },
	}
	for name, mutate := range cases {
		in := valid()
		mutate(&in)
		var ve *ValidationError
		if err := in.Normalize(); !errors.As(err, &ve) {
			t.Errorf("%s: expected validation error, got %v", name, err)
		}
	}
}

func TestSourceInputDefaults(t *testing.T) {
	in := SourceInput{Name: "  Stripe  "}
	if err := in.Normalize(); err != nil {
		t.Fatal(err)
	}
	if in.Name != "Stripe" || in.SignatureMode != SignatureHookRelay || in.SignatureHeader != DefaultSignatureHeader || in.IdempotencyHeader != DefaultIdempotencyHeader {
		t.Errorf("unexpected normalization: %+v", in)
	}
	bad := SourceInput{Name: "x", SignatureMode: "md5"}
	if bad.Normalize() == nil {
		t.Error("unknown signature mode accepted")
	}
}

func TestNewIDSortableAndValid(t *testing.T) {
	a := NewID("evt", time.UnixMilli(1_700_000_000_000))
	b := NewID("evt", time.UnixMilli(1_700_000_000_001))
	if !ValidID("evt", a) || !ValidID("evt", b) {
		t.Fatalf("invalid ids %q %q", a, b)
	}
	if !(a < b) {
		t.Errorf("ids not time-sortable: %s >= %s", a, b)
	}
	if ValidID("dlv", a) || ValidID("evt", a+"x") || ValidID("evt", strings.ToUpper(a)) {
		t.Error("ValidID accepted a malformed id")
	}
	seen := map[string]bool{}
	now := time.Now()
	for i := 0; i < 10000; i++ {
		id := NewID("evt", now)
		if seen[id] {
			t.Fatal("duplicate id generated")
		}
		seen[id] = true
	}
}

func TestRolePermissions(t *testing.T) {
	if !(&Principal{Role: RoleAdmin}).CanWrite() || (&Principal{Role: RoleViewer}).CanWrite() || (*Principal)(nil).CanWrite() {
		t.Error("unexpected role permissions")
	}
}
