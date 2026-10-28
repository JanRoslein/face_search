package main

import (
	"encoding/hex"
	"testing"
)

func TestEnvOr(t *testing.T) {
	t.Setenv("FS_TEST_ENVOR", "custom")
	if got := envOr("FS_TEST_ENVOR", "default"); got != "custom" {
		t.Errorf("envOr with set var = %q, want custom", got)
	}
	if got := envOr("FS_TEST_UNSET_VAR_XYZ", "default"); got != "default" {
		t.Errorf("envOr with unset var = %q, want default", got)
	}
	// empty string is treated as unset (documented behavior of loadConfig)
	t.Setenv("FS_TEST_EMPTY", "")
	if got := envOr("FS_TEST_EMPTY", "fallback"); got != "fallback" {
		t.Errorf("envOr with empty var = %q, want fallback", got)
	}
}

func TestAtoiEnv(t *testing.T) {
	cases := []struct {
		val  string
		def  int
		want int
	}{
		{"42", 10, 42},
		{"", 10, 10},    // unset -> default
		{"abc", 10, 10}, // not a number
		{"-5", 10, 10},  // below minimum (n < 1)
		{"0", 10, 10},   // zero rejected
		{"3", 10, 3},
	}
	for _, c := range cases {
		t.Setenv("FS_TEST_ATOI", c.val)
		if got := atoiEnv("FS_TEST_ATOI", c.def); got != c.want {
			t.Errorf("atoiEnv(%q, %d) = %d, want %d", c.val, c.def, got, c.want)
		}
	}
}

func TestRandomHex(t *testing.T) {
	h := randomHex(32)
	if len(h) != 64 {
		t.Fatalf("randomHex(32) length = %d, want 64", len(h))
	}
	if _, err := hex.DecodeString(h); err != nil {
		t.Errorf("randomHex output not valid hex: %v", err)
	}
	if h == randomHex(32) {
		t.Error("two randomHex outputs are identical — randomness broken?")
	}
}
