package main

import (
	"database/sql"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Regression: a template action that fails mid-range used to abort rendering
// after the first figure (gin writes partial HTML with status 200, so HTTP-level
// tests can miss it). Render case_detail directly and assert every image —
// including failed ones — reaches the output.
func TestCaseDetailRendersAllImagesIncludingFailed(t *testing.T) {
	st, err := LoadI18n("web/i18n")
	if err != nil {
		t.Fatal(err)
	}
	oldI18n := i18n
	i18n = st
	defer func() { i18n = oldI18n }()
	tmpl, err := loadTemplates("web/templates", st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cr := CaseRow{ID: "c1", Title: "T", Status: "ready", ImageCount: 2, FaceCount: 5, ProcessedCount: 2, FailedCount: 1, CreatedAt: now, IsOwner: true, OwnerName: "admin"}
	images := []ImageRow{
		{ID: "aaa", Filename: "faces_test.webp", Width: 740, Height: 512, SizeBytes: 1000, FaceCount: 5, Status: "done", URL: "/img/aaa"},
		{ID: "bbb", Filename: "corrupt.jpg", Width: 0, Height: 0, SizeBytes: 518, FaceCount: 0, Status: "failed", FailReason: sql.NullString{String: "pipeline: python service 400: could not decode image", Valid: true}, URL: "/img/bbb"},
	}
	data := gin.H{
		"Case":   cr,
		"Images": images,
		"Shares": []map[string]any{},
		"L":      I18n{lang: "en"},
		"User":   User{ID: 1, Username: "admin", Role: "admin"},
		"CSRF":   "",
		"Lang":   "en",
		"Year":   2026,
		"Langs":  st.LangOptions(),
	}
	var sb strings.Builder
	if err := tmpl.ExecuteTemplate(&sb, "case_detail", data); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()
	if got := strings.Count(out, "<figure"); got != 2 {
		t.Errorf("figures rendered = %d, want 2 (a template error mid-range truncates the page)", got)
	}
	for _, want := range []string{"corrupt.jpg", "could not decode image", ">Open</a>", `data-w="740"`, `download="faces_test.webp"`} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered page missing %q", want)
		}
	}
	if regexp.MustCompile(`\{\d+ (true|false)\}`).MatchString(out) {
		t.Error("rendered page contains a Go struct literal (unwrapped sql.Null* value)")
	}
}
