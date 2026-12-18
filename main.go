package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type Config struct {
	Port          string
	DSN           string
	PythonURL     string
	DataDir       string
	TemplatesDir  string
	I18nDir       string
	StaticDir     string
	SecureCookies bool
	AdminUser     string
	AdminPass     string
	SessionDays   int
	CSRFHours     int
	Workers       int
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func loadConfig() Config {
	return Config{
		Port:          envOr("FS_PORT", "8080"),
		DSN:           envOr("FS_DSN", "postgres://face_search:fs_pw_9f3k2m@localhost:5432/face_search?sslmode=disable"),
		PythonURL:     strings.TrimRight(envOr("FS_PY_URL", "http://127.0.0.1:8001"), "/"),
		DataDir:       envOr("FS_DATA_DIR", filepath.Join(".", "data")),
		TemplatesDir:  envOr("FS_TEMPLATES", filepath.Join(".", "web", "templates")),
		I18nDir:       envOr("FS_I18N", filepath.Join(".", "web", "i18n")),
		StaticDir:     envOr("FS_STATIC", filepath.Join(".", "web", "static")),
		SecureCookies: os.Getenv("FS_SECURE_COOKIES") == "true",
		AdminUser:     envOr("FS_ADMIN_USERNAME", ""),
		AdminPass:     os.Getenv("FS_ADMIN_PASSWORD"),
		SessionDays:   30,
		CSRFHours:     24, // requirement: CSRF tokens expire after 24 hours
		Workers:       atoiEnv("FS_WORKERS", 3),
	}
}

func atoiEnv(k string, def int) int {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 1 {
		return def
	}
	return n
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

var (
	cfg      Config
	db       *DB
	tmpl     *template.Template
	i18n     *I18nStore
	workers  *WorkerPool
	assetVer = fmt.Sprintf("%d", time.Now().Unix())
)

func main() {
	cfg = loadConfig()
	gin.SetMode(gin.ReleaseMode)

	var err error
	db, err = OpenDB(cfg.DSN)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer db.Close()

	if schemaPath := filepath.Join(".", "schema.sql"); fileExists(schemaPath) {
		if err := db.ApplySchema(schemaPath); err != nil {
			log.Fatalf("schema: %v", err)
		}
	}

	i18n, err = LoadI18n(cfg.I18nDir)
	if err != nil {
		log.Fatalf("i18n: %v", err)
	}
	tmpl, err = loadTemplates(cfg.TemplatesDir, i18n)
	if err != nil {
		log.Fatalf("templates: %v", err)
	}

	workers = NewWorkerPool(db, cfg.PythonURL, cfg.Workers)
	workers.Start()
	if n, err := workers.RecoverStuckCases(); err == nil && n > 0 {
		log.Printf("recovered %d stuck images for processing", n)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go db.CleanupLoop(ctx)

	r := newRouter()

	if cfg.AdminUser != "" && cfg.AdminPass != "" {
		if err := bootstrapAdmin(db, cfg.AdminUser, cfg.AdminPass); err != nil {
			log.Printf("bootstrap admin: %v", err)
		} else {
			log.Printf("admin user ensured: %s", cfg.AdminUser)
			if len(cfg.AdminPass) < 12 || cfg.AdminPass == "secret" {
				log.Printf("WARNING: weak admin password configured — set a strong FS_ADMIN_PASSWORD before exposing this host")
			}
		}
	}

	// No global Read/Write timeout: uploads can be up to 512 MB and must not
	// be cut off on slow links. IdleTimeout reclaims idle keep-alive conns.
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Printf("FaceSearch listening on :%s (python=%s)", cfg.Port, cfg.PythonURL)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
