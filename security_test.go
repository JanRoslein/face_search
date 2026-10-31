package main

import (
	"net/http"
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
