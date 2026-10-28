package main

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

var phRe = regexp.MustCompile(`\{[a-zA-Z_]+\}`)

func placeholders(s string) []string {
	m := phRe.FindAllString(s, -1)
	sort.Strings(m)
	return m
}

// setupI18n loads the real web/i18n directory into the package global.
func setupI18n(t *testing.T) *I18nStore {
	t.Helper()
	st, err := LoadI18n("web/i18n")
	if err != nil {
		t.Fatalf("LoadI18n: %v", err)
	}
	i18n = st
	return st
}

func TestI18nAllLanguagesPresent(t *testing.T) {
	st := setupI18n(t)
	want := []string{"en", "de", "fr", "es", "it", "pt", "nl", "pl", "cs", "sk", "sl", "hr",
		"sr", "bs", "mk", "bg", "ro", "hu", "et", "lv", "lt", "ga", "mt", "el", "tr", "ru",
		"fi", "sv", "da", "nb", "is", "ca", "eu", "gl", "sq"}
	if len(st.langs) != len(want) {
		t.Fatalf("expected %d languages, got %d: %v", len(want), len(st.langs), st.langs)
	}
	for _, l := range want {
		if _, ok := st.tables[l]; !ok {
			t.Errorf("missing language file for %q", l)
		}
	}
}

func TestI18nKeyParity(t *testing.T) {
	st := setupI18n(t)
	enKeys := map[string]bool{}
	for k := range st.tables["en"] {
		enKeys[k] = true
	}
	if len(enKeys) < 130 {
		t.Fatalf("en.json has only %d keys, expected >=130", len(enKeys))
	}
	for lang, m := range st.tables {
		if lang == "en" {
			continue
		}
		if len(m) != len(enKeys) {
			t.Errorf("%s: %d keys vs en %d", lang, len(m), len(enKeys))
			continue
		}
		for k := range m {
			if !enKeys[k] {
				t.Errorf("%s: unexpected key %q not in en.json", lang, k)
			}
		}
		for k := range enKeys {
			if _, ok := m[k]; !ok {
				t.Errorf("%s: missing key %q present in en.json", lang, k)
			}
		}
	}
}

func TestI18nPlaceholdersPreserved(t *testing.T) {
	st := setupI18n(t)
	for key, enVal := range st.tables["en"] {
		want := placeholders(enVal)
		if len(want) == 0 {
			continue
		}
		for lang, m := range st.tables {
			got := placeholders(m[key])
			if len(got) != len(want) {
				t.Errorf("%s %q: placeholders %v vs en %v", lang, key, got, want)
				continue
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("%s %q: placeholder mismatch at %d: %q vs %q", lang, key, i, got[i], want[i])
				}
			}
		}
	}
}

func TestI18nNoEmptyTranslations(t *testing.T) {
	st := setupI18n(t)
	for lang, m := range st.tables {
		for k, v := range m {
			if v == "" {
				t.Errorf("%s %q: empty translation", lang, k)
			}
		}
	}
}

func TestI18nTFallback(t *testing.T) {
	st := setupI18n(t)
	// unknown key -> returns the key itself
	if got := st.T("en", "no_such_key_xyz"); got != "no_such_key_xyz" {
		t.Errorf("unknown key: got %q, want the key itself", got)
	}
	// unknown language falls back to en
	enVal := st.tables["en"]["nav_search"]
	if got := st.T("zz", "nav_search"); got != enVal {
		t.Errorf("unknown lang fallback: got %q, want %q", got, enVal)
	}
	// TArgs substitutes placeholders
	got := st.TArgs("en", "hits_count", "n", "5")
	if got != "5 hit(s) found" {
		t.Errorf(`TArgs(hits_count, n=5) = %q, want "5 hit(s) found"`, got)
	}
	got = st.TArgs("en", "token_created_warn", "token", "fsk_abc123")
	if !strings.Contains(got, "fsk_abc123") {
		t.Errorf(`TArgs(token_created_warn) missing token: %q`, got)
	}
}

func TestI18nPResolution(t *testing.T) {
	st := setupI18n(t)
	i := I18n{lang: "en"}
	// prefixed code resolves in current language
	if got, want := i.P("serr", "no_access"), st.tables["en"]["serr_no_access"]; got != want {
		t.Errorf(`P("serr","no_access") = %q, want %q`, got, want)
	}
	// unknown code falls back to error_generic
	if got, want := i.P("serr", "totally_bogus_code"), st.tables["en"]["error_generic"]; got != want {
		t.Errorf(`P fallback = %q, want error_generic %q`, got, want)
	}
	// empty code -> empty string (no banner rendered)
	if got := i.P("err", ""); got != "" {
		t.Errorf(`P with empty code = %q, want ""`, got)
	}
	// bare full key also resolves (handlers sometimes pass the whole key)
	if got, want := i.P("", "serr_no_access"), st.tables["en"]["serr_no_access"]; got != want {
		t.Errorf(`P("","serr_no_access") = %q, want %q`, got, want)
	}
}
