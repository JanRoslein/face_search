package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestSecurityHeadersHSTSOnlyWhenSecure(t *testing.T) {
	old := cfg.SecureCookies
	defer func() { cfg.SecureCookies = old }()

	cfg.SecureCookies = false
	h := http.Header{}
	applySecurityHeaders(h)
	if got := h.Get("Strict-Transport-Security"); got != "" {
		t.Errorf("HSTS must not be sent over plain HTTP, got %q", got)
	}

	cfg.SecureCookies = true
	h = http.Header{}
	applySecurityHeaders(h)
	if got := h.Get("Strict-Transport-Security"); got == "" {
		t.Error("HSTS missing when SecureCookies=true")
	}
	for _, want := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options"} {
		if h.Get(want) == "" {
			t.Errorf("header %s not set", want)
		}
	}
}

func TestLoginTimingEqualizer(t *testing.T) {
	// The dummy hash must be a valid argon2id PHC string so that failed
	// logins for unknown usernames burn the same CPU as known ones.
	if dummyHash == "" || len(dummyHash) < 40 {
		t.Fatalf("dummy hash looks wrong: %q", dummyHash)
	}
	if !strings.HasPrefix(dummyHash, "$argon2id$") {
		t.Errorf("dummy hash must be argon2id PHC, got prefix %q", dummyHash[:10])
	}
	if VerifyPassword(dummyHash, "anything") {
		t.Error("dummy hash must never verify a real password")
	}
}
