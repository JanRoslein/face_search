package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// I18nStore holds per-language translations loaded from web/i18n/<lang>.json.
type I18nStore struct {
	tables map[string]map[string]string // lang -> key -> value
	langs  []string
}

func LoadI18n(dir string) (*I18nStore, error) {
	st := &I18nStore{tables: map[string]map[string]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		lang := strings.TrimSuffix(e.Name(), ".json")
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		m := map[string]string{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("i18n %s: %w", lang, err)
		}
		st.tables[lang] = m
		st.langs = append(st.langs, lang)
	}
	sort.Strings(st.langs)
	if _, ok := st.tables["en"]; !ok {
		return nil, fmt.Errorf("i18n: missing en.json (fallback language)")
	}
	return st, nil
}

func (st *I18nStore) T(lang, key string) string {
	if m, ok := st.tables[lang]; ok {
		if v, ok := m[key]; ok && v != "" {
			return v
		}
	}
	if v, ok := st.tables["en"][key]; ok {
		return v
	}
	return key
}

func (st *I18nStore) TArgs(lang, key string, kv ...string) string {
	s := st.T(lang, key)
	for i := 0; i+1 < len(kv); i += 2 {
		s = strings.ReplaceAll(s, "{"+kv[i]+"}", kv[i+1])
	}
	return s
}

func (st *I18nStore) Langs() []string { return st.langs }

// langNames are the endonyms shown in the language switcher.
var langNames = map[string]string{
	"en": "English", "de": "Deutsch", "fr": "Français", "es": "Español", "it": "Italiano",
	"pt": "Português", "nl": "Nederlands", "pl": "Polski", "cs": "Čeština", "sk": "Slovenčina",
	"sl": "Slovenščina", "hr": "Hrvatski", "sr": "Српски", "bs": "Bosanski", "mk": "Македонски",
	"bg": "Български", "ro": "Română", "hu": "Magyar", "et": "Eesti", "lv": "Latviešu",
	"lt": "Lietuvių", "ga": "Gaeilge", "mt": "Malti", "el": "Ελληνικά", "tr": "Türkçe",
	"ru": "Русский", "fi": "Suomi", "sv": "Svenska", "da": "Dansk", "nb": "Norsk bokmål",
	"is": "Íslenska", "ca": "Català", "eu": "Euskara", "gl": "Galego", "sq": "Shqip",
}

type LangOption struct {
	Code string
	Name string
}

// LangOptions returns available languages with endonyms, sorted by code.
func (st *I18nStore) LangOptions() []LangOption {
	out := make([]LangOption, 0, len(st.langs))
	for _, l := range st.langs {
		name := langNames[l]
		if name == "" {
			name = l
		}
		out = append(out, LangOption{l, name})
	}
	return out
}

// resolveLang picks the UI language: cookie fs_lang > Accept-Language > en.
func (st *I18nStore) resolveLang(c *gin.Context) string {
	if v, err := c.Cookie("fs_lang"); err == nil {
		if _, ok := st.tables[v]; ok {
			return v
		}
	}
	for _, part := range strings.Split(c.GetHeader("Accept-Language"), ",") {
		code := strings.ToLower(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]))
		if code == "" {
			continue
		}
		if _, ok := st.tables[code]; ok {
			return code
		}
		base := strings.SplitN(code, "-", 2)[0]
		if _, ok := st.tables[base]; ok {
			return base
		}
	}
	return "en"
}

// I18n is the per-request helper passed into templates as .L
type I18n struct{ lang string }

func (i I18n) T(key string) string { return i18n.T(i.lang, key) }

func (i I18n) TArgs(key string, kv ...string) string { return i18n.TArgs(i.lang, key, kv...) }

// P resolves a prefixed error/message code: tries prefix_code in the current
// language, then en, then the bare code (handlers sometimes pass full keys),
// and finally falls back to error_generic.
func (i I18n) P(prefix, code string) string {
	if code == "" {
		return ""
	}
	k := prefix + "_" + code
	if v, ok := i18n.tables[i.lang][k]; ok && v != "" {
		return v
	}
	if v, ok := i18n.tables["en"][k]; ok {
		return v
	}
	if v, ok := i18n.tables[i.lang][code]; ok && v != "" {
		return v
	}
	if v, ok := i18n.tables["en"][code]; ok {
		return v
	}
	return i.T("error_generic")
}

// SetLangCookie is the handler for /lang?code=xx
func SetLangHandler(st *I18nStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		code := c.Query("code")
		if _, ok := st.tables[code]; !ok {
			c.Redirect(http.StatusFound, "/")
			return
		}
		c.SetSameSite(http.SameSiteLaxMode)
		c.SetCookie("fs_lang", code, 365*24*3600, "/", "", cfg.SecureCookies, false)
		ref := c.GetHeader("Referer")
		if ref == "" || strings.Contains(ref, "/lang?") {
			ref = "/"
		}
		c.Redirect(http.StatusFound, ref)
	}
}
