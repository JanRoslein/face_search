package main

import (
	"strings"
	"testing"
)

func TestHashPasswordVerifyRoundtrip(t *testing.T) {
	pw := "correct horse battery staple"
	hash, err := hashPassword(pw)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Errorf("hash does not look like PHC argon2id: %q", hash[:30])
	}
	if !VerifyPassword(hash, pw) {
		t.Error("VerifyPassword rejected the correct password")
	}
	if VerifyPassword(hash, "correct horse battery staplE") {
		t.Error("VerifyPassword accepted a wrong password")
	}
	// two hashes of the same password must differ (random salt)
	h2, _ := hashPassword(pw)
	if h2 == hash {
		t.Error("two hashes of the same password are identical — salt not random?")
	}
}

func TestVerifyPasswordMalformed(t *testing.T) {
	bad := []string{
		"",
		"plaintext",
		"$argon2$v=19$m=65536,t=3,p=4$c2FsdA==$aGFzaA==", // wrong algorithm tag
		"$argon2id$v=18$m=65536,t=3,p=4$c2FsdA==$aGFzaA==", // wrong version
		"$argon2id$v=19$m=65536,t=3,p=4$!!!notbase64$$$x",  // bad salt encoding
		"$argon2id$v=19$m=0,t=3,p=4$c2FsdA==$aGFzaA==",     // m=0 rejected
		"short$only$few",
	}
	for _, s := range bad {
		if VerifyPassword(s, "anything") {
			t.Errorf("VerifyPassword accepted malformed input %q", s)
		}
	}
}

func TestConstantTimeEq(t *testing.T) {
	if !constantTimeEq("same-value-123", "same-value-123") {
		t.Error("equal strings reported unequal")
	}
	if constantTimeEq("same-value-123", "same-value-124") {
		t.Error("different same-length strings reported equal")
	}
	if constantTimeEq("short", "much-longer-string") {
		t.Error("different-length strings reported equal")
	}
}

func TestUsernameRegex(t *testing.T) {
	valid := []string{"000001", "999999", "123456"}
	for _, u := range valid {
		if !usernameRe.MatchString(u) {
			t.Errorf("username %q should be accepted (strict 6 digits)", u)
		}
	}
	invalid := []string{
		"",          // empty
		"12345",     // too short
		"1234567",   // too long
		"abcdef",    // letters
		"abc123",    // mixed
		"12a456",    // one letter inside
		" 12345",    // leading space (handler trims, regex must not accept)
		"12 345",    // inner space
		"-12345",    // sign
		"12345\n",   // newline
	}
	for _, u := range invalid {
		if usernameRe.MatchString(u) {
			t.Errorf("username %q should be rejected", u)
		}
	}
}
