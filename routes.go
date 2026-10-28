package main

import (
	"fmt"
	"html/template"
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

func newRouter() *gin.Engine {
	r := gin.New()
	r.Use(gin.Recovery())
	r.SetHTMLTemplate(tmpl)
	r.Static("/static", cfg.StaticDir)

	// public (login/register are rate-limited; SameSite=Lax cookies + no session
	// yet make CSRF inapplicable pre-auth by design)
	r.GET("/login", LoginPage)
	r.POST("/login", LoginHandler)
	r.GET("/register", RegisterPage)
	r.POST("/register", RegisterHandler)
	r.GET("/lang", SetLangHandler(i18n))

	// authenticated web UI (CSRF enforcement deferred to the security step)
	auth := r.Group("", requireAuth())
	{
		auth.GET("/", DashboardPage)
		auth.POST("/logout", LogoutHandler)

		auth.POST("/cases", CreateCaseHandler)
		auth.GET("/case/:id", CaseDetailPage)
		auth.POST("/case/:id/delete", DeleteCaseHandler)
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

	admin := r.Group("/admin", requireAuth(), requireAdmin())
	{
		admin.GET("", AdminPage)
		admin.POST("/users", AdminAddUserHandler)
		admin.POST("/users/delete", AdminDeleteUserHandler)
		admin.POST("/users/role", AdminSetRoleHandler)
	}

	// REST API v1 — Bearer token auth, no CSRF (stateless clients)
	api := r.Group("/api/v1", apiAuth())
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
