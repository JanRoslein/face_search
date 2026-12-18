package main

import (
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"

	"github.com/gin-gonic/gin"
)

func loadTemplates(dir string, st *I18nStore) (*template.Template, error) {
	funcs := template.FuncMap{
		"bytes": humanBytes,
		"add":   func(a, b int) int { return a + b },
		"pct": func(done, total int) int {
			if total <= 0 {
				return 0
			}
			p := done * 100 / total
			if p > 100 {
				p = 100
			}
			return p
		},
	}
	return template.New("").Funcs(funcs).ParseGlob(filepath.Join(dir, "*.html"))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func DocsPage(c *gin.Context) { renderPage(c, 200, "docs", gin.H{}) }

func HowItWorksPage(c *gin.Context) { renderPage(c, 200, "how_it_works", gin.H{}) }

// applySecurityHeaders sets baseline defensive response headers. The CSP allows
// 'unsafe-inline' for scripts and styles because the layout uses a pre-paint
// theme script and inline style attributes; tighten once those move to files.
func applySecurityHeaders(h http.Header) {
	csp := "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	// HSTS only makes sense (and is safe to send) when cookies are Secure,
	// i.e. the app sits behind TLS termination.
	if cfg.SecureCookies {
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		applySecurityHeaders(c.Writer.Header())
		c.Next()
	}
}

func newRouter() *gin.Engine {
	r := gin.New()
	// Do not trust forwarded-client-IP headers by default; prevents spoofing of
	// rate limits and audit IPs when not behind a trusted reverse proxy.
	_ = r.SetTrustedProxies(nil)
	r.Use(gin.Recovery())
	r.Use(securityHeaders())
	r.MaxMultipartMemory = 64 << 20 // 64 MB in-memory; larger parts spill to temp files
	r.SetHTMLTemplate(tmpl)
	r.Static("/static", cfg.StaticDir)

	// public (login/register are rate-limited; SameSite=Lax cookies + no session
	// yet make CSRF inapplicable pre-auth by design)
	r.GET("/login", LoginPage)
	r.POST("/login", LoginHandler)
	r.GET("/register", RegisterPage)
	r.POST("/register", RegisterHandler)
	r.GET("/lang", SetLangHandler(i18n))

	// authenticated web UI (CSRF enforced on all state-changing routes)
	auth := r.Group("", requireAuth(), requireCSRF())
	{
		auth.GET("/", DashboardPage)
		auth.POST("/logout", LogoutHandler)

		auth.POST("/cases", CreateCaseHandler)
		auth.GET("/case/:id", CaseDetailPage)
		auth.POST("/case/:id/delete", DeleteCaseHandler)
		auth.POST("/case/:id/stop", StopCaseHandler)
		auth.POST("/case/:id/resume", ResumeCaseHandler)
		auth.POST("/case/:id/share", ShareHandler)
		auth.POST("/case/:id/unshare", UnshareHandler)
		auth.POST("/case/:id/upload", UploadHandler)
		auth.GET("/case/:id/download", CaseDownloadHandler)
		auth.GET("/case/:id/status", CaseStatusJSON)

		auth.GET("/img/:id", ServeImage)
		auth.GET("/probe/:id", ServeProbe)

		auth.GET("/search", SearchPage)
		auth.GET("/faces-picker", FacesPickerHandler)
		auth.POST("/searches", CreateSearchHandler)
		auth.GET("/searches/:id", SearchResultsPage)
		auth.GET("/searches/:id/download", DownloadHandler)

		auth.POST("/faces/:id/tag", TagFaceHandler)
		auth.DELETE("/faces/:id/tag", UntagFaceHandler)

		auth.GET("/profile", ProfilePage)
		auth.POST("/profile/password", ChangePasswordHandler)
		auth.POST("/profile/tokens", CreateTokenHandler)
		auth.POST("/profile/tokens/revoke", RevokeTokenHandler)

		auth.GET("/docs", DocsPage)
		auth.GET("/how-it-works", HowItWorksPage)
	}

	admin := r.Group("/admin", requireAuth(), requireAdmin(), requireCSRF())
	{
		admin.GET("", AdminPage)
		admin.POST("/users", AdminAddUserHandler)
		admin.POST("/users/delete", AdminDeleteUserHandler)
		admin.POST("/users/role", AdminSetRoleHandler)
	}

	// REST API v1 — Bearer token auth, no CSRF (stateless clients), rate-limited
	api := r.Group("/api/v1", apiAuth(), apiLimiter.ginMiddleware())
	{
		api.GET("/me", APIMe)
		api.GET("/cases", APICasesList)
		api.POST("/cases", APICaseCreate)
		api.GET("/cases/:id", APICaseGet)
		api.DELETE("/cases/:id", APICaseDelete)
		api.POST("/cases/:id/images", APICaseUpload)
		api.GET("/cases/:id/faces", APICaseFaces)
		api.POST("/searches", APISearchCreate)
		api.GET("/searches/:id", APISearchGet)
		api.GET("/searches/:id/download", DownloadHandler)
		api.POST("/faces/:id/tag", APITagFace)
		api.DELETE("/faces/:id/tag", APIUntagFace)
		api.GET("/my-stats", APIMyStats)
		api.GET("/stats", APIStats)
	}

	return r
}
