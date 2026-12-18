package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"
)

// ---------- password hashing (argon2id, memory-hard) ----------

const argon2Enc = "$argon2id$v=19$m=65536,t=3,p=4$"

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)
	// argon2Enc already ends with '$', so only one separator before the hash.
	return fmt.Sprintf("%s%s$%s", argon2Enc, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(hash)), nil
}

// VerifyPassword checks a PHC argon2id string "$argon2id$v=19$m=..,t=..,p=..$salt$hash".
func VerifyPassword(encoded, password string) bool {
	parts := strings.SplitN(encoded, "$", 6)
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is a precomputed argon2id hash used to equalize login timing for
// unknown usernames (prevents username enumeration via response-time deltas).
var dummyHash = func() string {
	h, err := hashPassword("timing-equalizer-dummy-value")
	if err != nil {
		panic(err) // crypto/rand failure at init is fatal anyway
	}
	return h
}()

// ---------- sessions ----------

type Session struct {
	ID            string
	UserID        int64
	CSRFHash      string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	CSRFExpiresAt time.Time
}

const sessionCookie = "fs_session"

func setSessionCookie(c *gin.Context, value string, maxAgeSec int) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookie, value, maxAgeSec, "/", "", cfg.SecureCookies, true)
}

// createSession stores a new session row and returns it. The CSRF hash column
// is filled with a unique random placeholder (CSRF enforcement is deferred to
// the security hardening step).
func createSession(userID int64) (*Session, error) {
	id := uuid.NewString()
	sess := &Session{
		ID:            id,
		UserID:        userID,
		CSRFHash:      randomHex(32),
		CreatedAt:     time.Now(),
		ExpiresAt:     time.Now().Add(time.Duration(cfg.SessionDays) * 24 * time.Hour),
		CSRFExpiresAt: time.Now().Add(time.Duration(cfg.CSRFHours) * time.Hour),
	}
	_, err := db.Pool.Exec(`INSERT INTO sessions (id, user_id, csrf_token_hash, expires_at, csrf_expires_at)
		VALUES ($1,$2,$3,$4,$5)`, sess.ID, userID, sess.CSRFHash, sess.ExpiresAt, sess.CSRFExpiresAt)
	return sess, err
}

func loadSession(c *gin.Context) (*Session, error) {
	v, err := c.Cookie(sessionCookie)
	if err != nil || v == "" {
		return nil, fmt.Errorf("no session")
	}
	var s Session
	err = db.Pool.QueryRow(`SELECT id, user_id, csrf_token_hash, created_at, expires_at, csrf_expires_at
		FROM sessions WHERE id=$1`, v).Scan(&s.ID, &s.UserID, &s.CSRFHash, &s.CreatedAt, &s.ExpiresAt, &s.CSRFExpiresAt)
	if err != nil {
		return nil, err
	}
	if time.Now().After(s.ExpiresAt) {
		db.Pool.Exec(`DELETE FROM sessions WHERE id=$1`, s.ID)
		return nil, fmt.Errorf("session expired")
	}
	return &s, nil
}

// ---------- rate limiting (login/register brute-force protection) ----------

type rateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	rl := &rateLimiter{hits: map[string][]time.Time{}, limit: limit, window: window}
	go rl.gcLoop()
	return rl
}

func (r *rateLimiter) gcLoop() {
	for range time.Tick(5 * time.Minute) {
		r.mu.Lock()
		cutoff := time.Now().Add(-r.window)
		for k, ts := range r.hits {
			i := 0
			for i < len(ts) && ts[i].Before(cutoff) {
				i++
			}
			if i == len(ts) {
				delete(r.hits, k)
			} else {
				r.hits[k] = ts[i:]
			}
		}
		r.mu.Unlock()
	}
}

// Allow records a hit and reports whether the action is still permitted.
func (r *rateLimiter) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-r.window)
	ts := r.hits[key]
	i := 0
	for i < len(ts) && ts[i].Before(cutoff) {
		i++
	}
	if len(ts)-i >= r.limit {
		return false
	}
	r.hits[key] = append(ts[i:], now)
	return true
}

// ginMiddleware adapts the limiter to a route group (keyed by client IP).
func (r *rateLimiter) ginMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !r.Allow("api|" + c.ClientIP()) {
			c.AbortWithStatus(http.StatusTooManyRequests)
			return
		}
		c.Next()
	}
}

var (
	loginLimiter    = newRateLimiter(5, 10*time.Minute) // per ip+username
	registerLimiter = newRateLimiter(3, time.Hour)      // per IP
	apiLimiter      = newRateLimiter(60, time.Minute)   // per IP, REST API v1
)

// ---------- user model & middleware ----------

type User struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
	CreatedAt   time.Time
}

// Value receiver: the user is stored as a plain value in the gin context,
// and html/template cannot call pointer-receiver methods on interface values.
func (u User) Name() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return "Officer " + u.Username
}

var usernameRe = regexp.MustCompile(`^[0-9]{6}$`)

// requireAuth loads the session+user into the context for web routes.
func requireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		sess, err := loadSession(c)
		if err != nil {
			setSessionCookie(c, "", -1)
			c.Redirect(http.StatusFound, "/login")
			c.Abort()
			return
		}
		var u User
		err = db.Pool.QueryRow(`SELECT id, username, display_name, role, created_at FROM users WHERE id=$1`, sess.UserID).
			Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.CreatedAt)
		if err != nil {
			invalidateSession(c)
			c.Redirect(http.StatusFound, "/login")
			c.Abort()
			return
		}
		c.Set("session", sess)
		c.Set("user", u)
		c.Next()
	}
}

func requireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		u := c.MustGet("user").(User)
		if u.Role != "admin" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	}
}

func currentUser(c *gin.Context) User { return c.MustGet("user").(User) }

// ---------- auth handlers (web) ----------

func renderPage(c *gin.Context, code int, name string, data gin.H) {
	if data == nil {
		data = gin.H{}
	}
	u, _ := c.Get("user")
	lang := i18n.resolveLang(c)
	data["L"] = I18n{lang: lang}
	data["User"] = u
	if sessVal, ok := c.Get("session"); ok {
		data["CSRF"] = currentCSRFToken(c, sessVal.(*Session))
	} else {
		data["CSRF"] = "" // public pages (login/register): no session yet, CSRF not applicable
	}
	data["Lang"] = lang
	data["Year"] = time.Now().Year()
	data["Langs"] = i18n.LangOptions()
	data["AssetVer"] = assetVer
	// page templates wrap their content in {{define "name"}} blocks, so we
	// execute by the defined name (not the file name).
	c.HTML(code, name, data)
}

// currentCSRFToken returns the session's live CSRF token (the random value in
// sessions.csrf_token_hash). When its 24h window has elapsed the token is
// rotated, so tokens presented after expiry no longer match and are rejected.
func currentCSRFToken(c *gin.Context, sess *Session) string {
	if time.Now().After(sess.CSRFExpiresAt) {
		fresh := randomHex(32)
		db.Pool.Exec(`UPDATE sessions SET csrf_token_hash=$2, csrf_expires_at=$3 WHERE id=$1`,
			sess.ID, fresh, time.Now().Add(time.Duration(cfg.CSRFHours)*time.Hour))
		sess.CSRFHash = fresh
		c.Set("session", sess)
	}
	return sess.CSRFHash
}

// requireCSRF enforces CSRF protection on authenticated state-changing routes.
// The token is accepted from the X-CSRF-Token header (fetch/XHR, see app.js) or
// the "csrf" form field (native forms). Comparison is constant-time.
func requireCSRF() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		sessVal, ok := c.Get("session")
		if !ok {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		want := currentCSRFToken(c, sessVal.(*Session))
		got := c.GetHeader("X-CSRF-Token")
		if got == "" {
			got = c.PostForm("csrf")
		}
		if !constantTimeEq(got, want) {
			log.Printf("csrf mismatch: user_id=%d ip=%s path=%s", sessVal.(*Session).UserID, c.ClientIP(), c.Request.URL.Path)
			if wantsJSON(c) {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "csrf"})
			} else {
				c.AbortWithStatus(http.StatusForbidden)
			}
			return
		}
		c.Next()
	}
}

func constantTimeEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func invalidateSession(c *gin.Context) {
	sess := c.MustGet("session").(*Session)
	db.Pool.Exec(`DELETE FROM sessions WHERE id=$1`, sess.ID)
	setSessionCookie(c, "", -1)
}

// ---------- login / register / logout ----------

func LoginPage(c *gin.Context) {
	errKey := c.Query("err")
	data := gin.H{"Err": errKey, "Msg": c.Query("msg"), "FlashUser": c.Query("u")}
	renderPage(c, 200, "login", data)
}

func RegisterPage(c *gin.Context) {
	renderPage(c, 200, "register", gin.H{})
}

func LoginHandler(c *gin.Context) {
	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")
	key := c.ClientIP() + "|" + username
	if !loginLimiter.Allow(key) {
		renderPage(c, 200, "login", gin.H{"Err": "locked"})
		return
	}
	var u User
	var hash string
	err := db.Pool.QueryRow(`SELECT id, username, display_name, role, created_at, password_hash FROM users WHERE username=$1`, username).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.CreatedAt, &hash)
	if err != nil {
		VerifyPassword(dummyHash, password) // burn equivalent time; result discarded
		db.Audit(sql.NullInt64{}, "login_failed", username, c.ClientIP())
		renderPage(c, 200, "login", gin.H{"Err": "bad_credentials"})
		return
	}
	if !VerifyPassword(hash, password) {
		db.Audit(sql.NullInt64{}, "login_failed", username, c.ClientIP())
		renderPage(c, 200, "login", gin.H{"Err": "bad_credentials"})
		return
	}
	sess, err := createSession(u.ID)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	db.Pool.Exec(`UPDATE users SET last_login_at=now() WHERE id=$1`, u.ID)
	setSessionCookie(c, sess.ID, cfg.SessionDays*24*3600)
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "login", username, c.ClientIP())
	c.Redirect(http.StatusFound, "/")
}

func RegisterHandler(c *gin.Context) {
	if !registerLimiter.Allow(c.ClientIP()) {
		renderPage(c, 200, "register", gin.H{"Err": "too_many"})
		return
	}
	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")
	confirm := c.PostForm("password2")
	displayName := strings.TrimSpace(c.PostForm("display_name"))

	var errKey string
	switch {
	case !usernameRe.MatchString(username):
		errKey = "err_username_format"
	case len(password) < 8:
		errKey = "err_password_short"
	case password != confirm:
		errKey = "err_password_mismatch"
	default:
		var exists int
		db.Pool.QueryRow(`SELECT count(*) FROM users WHERE username=$1`, username).Scan(&exists)
		if exists > 0 {
			errKey = "err_user_exists"
		} else {
			hash, err := hashPassword(password)
			if err != nil {
				c.Error(err)
				c.Status(500)
				return
			}
			var id int64
			err = db.Pool.QueryRow(`INSERT INTO users (username, password_hash, display_name) VALUES ($1,$2,$3) RETURNING id`,
				username, hash, displayName).Scan(&id)
			if err != nil {
				c.Error(err)
				c.Status(500)
				return
			}
			db.Audit(sql.NullInt64{Int64: id, Valid: true}, "register", username, c.ClientIP())
			sess, err := createSession(id)
			if err != nil {
				c.Error(err)
				c.Status(500)
				return
			}
			setSessionCookie(c, sess.ID, cfg.SessionDays*24*3600)
			c.Redirect(http.StatusFound, "/")
			return
		}
	}
	renderPage(c, 200, "register", gin.H{"Err": errKey, "FlashUser": username})
}

func LogoutHandler(c *gin.Context) {
	if sess, err := loadSession(c); err == nil {
		db.Pool.Exec(`DELETE FROM sessions WHERE id=$1`, sess.ID)
	}
	setSessionCookie(c, "", -1)
	c.Redirect(http.StatusFound, "/login")
}

// ---------- profile: password change + API tokens ----------

func ProfilePage(c *gin.Context) {
	u := currentUser(c)
	renderPage(c, 200, "profile", gin.H{"Tokens": loadAPITokens(u.ID), "Msg": c.Query("msg")})
}

func ChangePasswordHandler(c *gin.Context) {
	u := currentUser(c)
	cur := c.PostForm("current_password")
	nw := c.PostForm("new_password")
	conf := c.PostForm("confirm_password")
	var hash string
	db.Pool.QueryRow(`SELECT password_hash FROM users WHERE id=$1`, u.ID).Scan(&hash)
	if !VerifyPassword(hash, cur) {
		c.Redirect(http.StatusFound, "/profile?msg=bad_current")
		return
	}
	if len(nw) < 8 || nw != conf {
		c.Redirect(http.StatusFound, "/profile?msg=weak_password")
		return
	}
	newHash, err := hashPassword(nw)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	db.Pool.Exec(`UPDATE users SET password_hash=$1 WHERE id=$2`, newHash, u.ID)
	// A password change invalidates every live session for this user, so a
	// stolen cookie stops working immediately. The current session is included;
	// the user signs in again with the new password.
	db.Pool.Exec(`DELETE FROM sessions WHERE user_id=$1`, u.ID)
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "password_changed", "", c.ClientIP())
	setSessionCookie(c, "", -1)
	c.Redirect(http.StatusFound, "/login?msg=password_changed")
}

func loadAPITokens(userID int64) []map[string]any {
	var tokens []map[string]any
	rows, err := db.Pool.Query(`SELECT id, name, created_at, COALESCE(expires_at,'epoch'), last_used_at FROM api_tokens WHERE user_id=$1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return tokens
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var name string
		var created, expires time.Time
		var lastUsed sql.NullTime
		rows.Scan(&id, &name, &created, &expires, &lastUsed)
		tokens = append(tokens, map[string]any{
			"ID": id, "Name": name, "Created": created,
			"Expires": expires, "NeverExpire": expires.Equal(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)),
			"LastUsed": lastUsed,
		})
	}
	return tokens
}

func CreateTokenHandler(c *gin.Context) {
	u := currentUser(c)
	name := strings.TrimSpace(c.PostForm("token_name"))
	if name == "" {
		name = "api"
	}
	daysStr := c.PostForm("expires_days")
	var expires sql.NullTime
	if d, err := strconv.Atoi(daysStr); err == nil && d > 0 {
		expires = sql.NullTime{Time: time.Now().Add(time.Duration(d) * 24 * time.Hour), Valid: true}
	}
	raw := "fsk_" + randomHex(32)
	sum := sha256.Sum256([]byte(raw))
	var id string
	err := db.Pool.QueryRow(`INSERT INTO api_tokens (user_id, name, token_hash, expires_at) VALUES ($1,$2,$3,$4) RETURNING id`,
		u.ID, name, hex.EncodeToString(sum[:]), expires).Scan(&id)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "api_token_created", name, c.ClientIP())
	renderPage(c, 200, "profile", gin.H{"NewToken": raw, "Tokens": loadAPITokens(u.ID)})
}

func RevokeTokenHandler(c *gin.Context) {
	u := currentUser(c)
	id := c.PostForm("token_id")
	db.Pool.Exec(`DELETE FROM api_tokens WHERE id=$1 AND user_id=$2`, id, u.ID)
	c.Redirect(http.StatusFound, "/profile?msg=revoked")
}

// bootstrapAdmin creates the initial admin account when FS_ADMIN_* are set.
func bootstrapAdmin(d *DB, username, password string) error {
	if !usernameRe.MatchString(username) {
		return fmt.Errorf("admin username must be 6 digits: %q", username)
	}
	var n int
	d.Pool.QueryRow(`SELECT count(*) FROM users`).Scan(&n)
	if n > 0 {
		return nil // already bootstrapped
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	_, err = d.Pool.Exec(`INSERT INTO users (username, password_hash, display_name, role) VALUES ($1,$2,'Administrator','admin')`, username, hash)
	return err
}
