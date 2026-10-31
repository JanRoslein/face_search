# FaceSearch security review & hardening plan

## Goal

Close the concrete gaps found in a full security review of this app (default credentials, no TLS/secure-cookie story, login timing enumeration, session survival after password change, last-admin lockout, root containers) with TDD-verified fixes and standard deployment hardening — without changing any feature behavior.

## Findings from the review (what this plan fixes)

| # | Severity | Location | Finding |
|---|----------|----------|---------|
| F1 | HIGH | `docker-compose.yml:16,47,53-54` | Hardcoded credentials committed to git: `POSTGRES_PASSWORD: secret`, `FS_ADMIN_PASSWORD: secret`. The live stack runs admin `100000/secret`. |
| F2 | HIGH | `routes.go:49-58`, `main.go:51` | No TLS story. `SecureCookies` defaults to false and there is no HSTS header at all, so session cookies (and biometric data) travel in cleartext if the app is ever exposed beyond localhost. |
| F3 | HIGH | `auth.go:341-347` (`LoginHandler`) | Username enumeration via timing: for a nonexistent username the query errors and `VerifyPassword` (argon2id, ~50–100 ms) is **skipped**, so "user exists" vs "not exists" is measurable. Usernames are 6 digits — only 900k possibilities. |
| F4 | MEDIUM | `auth.go:445-469` (`ChangePasswordHandler`) | Password change does not invalidate existing sessions — a stolen session cookie keeps working after the victim changes their password. |
| F5 | MEDIUM | `admin.go:122-155` | No last-admin protection: an admin can demote or delete the **last** remaining admin (self-delete is blocked, deleting/demoting another/last admin is not) → permanent lockout; `bootstrapAdmin` will never re-run because the users table is non-empty. |
| F6 | MEDIUM | `Dockerfile.api`, `python_service/Dockerfile` | Both containers run as root (no `USER`). A code-execution RCE in either container starts as root inside the container and can read the `/data` bind mount metadata. |
| F7 | LOW | `main.go:132` | `http.Server` sets only `ReadHeaderTimeout`; no `IdleTimeout`. |
| F8 | LOW | `.gitignore` | Only `data/uploads/` is ignored; `data/probes/` (uploaded probe images) is not covered. Also 183 MB of ONNX model weights are committed to git (`models/buffalo_l/`) — repo hygiene, not a vulnerability (weights are public). |

### What is ALREADY solid — do NOT regress these

- **Passwords**: argon2id with OWASP-recommended params (m=64 MiB, t=3, p=4), 16-byte random salt, `subtle.ConstantTimeCompare` (`auth.go:26-59`).
- **CSRF**: enforced on every authenticated state-changing route via `requireCSRF()` — token from `X-CSRF-Token` header (app.js reads `<meta name="csrf">`) or `csrf` form field, constant-time compare, 24 h rotation (`auth.go:283-311`, `routes.go:77`).
- **SQL injection**: every query is parameterized (`$1…$n`); no string-built SQL anywhere (verified by grep).
- **Uploads**: 64 MB/file + 512 MB zip caps, magic-byte validation per extension, zip-slip protection via `sanitizeFilename`, `__MACOSX` skip, uncompressed-total zip-bomb guard (`upload.go`).
- **Authorization / IDOR**: `canAccessCase()` (owner-or-shared) gates `/img/:id`, case pages/status/download; probes are scoped to `user_id`; search runs and downloads are scoped to their creator; face tags are per-user. API v1 uses hashed (sha256) bearer tokens with expiry + 60 req/min/IP limiter (`api.go:apiAuth`).
- **Rate limiting**: login 5/10 min per IP+username, register 3/h per IP, API 60/min per IP (`auth.go:178-182`).
- **Headers**: CSP (with `frame-ancestors 'none'`, `form-action 'self'`), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy` (`routes.go:49-58`).
- **Ops**: gin in ReleaseMode, `ReadHeaderTimeout: 10s`, audit log table + admin view, session/token cleanup loop, files written 0640 / dirs 0750, db and python services are NOT port-mapped (internal compose network only).

## Environment setup (do once before Task 0)

```bash
cd /home/parrot/Documents/face_search
export PATH=$PATH:/usr/local/go/bin && go version   # expect: go version go1.27.x linux/amd64
docker ps --format '{{.Names}}' | grep fs-test-db   # integration tests need this; if absent:
# docker run -d --name fs-test-db pgvector/pgvector:pg16 \
#   -e POSTGRES_USER=face_search -e POSTGRES_PASSWORD=secret -e POSTGRES_DB=face_search
```

Integration tests (`integration_test.go`) run against a live Postgres + live Python service and print `SKIP integration tests (...)` in `TestMain` if either is unreachable — **always confirm that line is absent** when you expect them to run. Host quirk: `docker compose up -d` must be run with the terminal tool's `background=true`.

## Step-by-step tasks

### Task 0 — Baseline (2 min)

```bash
git add -A && git commit -m "chore: security hardening baseline" 
go test -count=1 . 2>&1 | tail -2   # expect: ok  facesearch  ~20s, NO "SKIP integration tests" line
```

---

### Task 1 — Externalize credentials from docker-compose.yml (F1) (5 min)

**1a. Create `.env.example`** (new file at repo root):

```dotenv
# Copy to .env and set real values:  cp .env.example .env && editor .env
# .env is gitignored; never commit it.

# Postgres superuser password for the internal db container.
FS_DB_PASSWORD=change-me-32-random-chars-minimum

# Initial admin account — created ONLY while the users table is empty,
# then FS_ADMIN_* are ignored on subsequent boots. Use a strong password.
FS_ADMIN_USERNAME=100000
FS_ADMIN_PASSWORD=change-me-strong-password-min-12-chars
```

**1b. `.gitignore`**: append one line:

```
.env
```

(also change `data/uploads/` to `data/` — that is Task 7, but do it here if you prefer; either way the final state must be `data/`).

**1c. `docker-compose.yml`** — replace the three hardcoded values with interpolation (the `:?` form makes compose fail fast when `.env` is missing):

- line 16: `POSTGRES_PASSWORD: secret` → `POSTGRES_PASSWORD: ${FS_DB_PASSWORD:?set FS_DB_PASSWORD in .env}`
- line 47: `FS_DSN: postgres://face_search:***@db:5432/face_search?sslmode=disable` → `FS_DSN: postgres://face_search:${FS_DB_PASSWORD}@db:5432/face_search?sslmode=disable`
- lines 53-54: 
  ```yaml
      FS_ADMIN_USERNAME: "100000"
      FS_ADMIN_PASSWORD: secret
  ```
  →
  ```yaml
      FS_ADMIN_USERNAME: ${FS_ADMIN_USERNAME:-100000}
      FS_ADMIN_PASSWORD: ${FS_ADMIN_PASSWORD:?set FS_ADMIN_PASSWORD in .env}
  ```

**1d. `main.go`** — after the successful bootstrap log (line ~128, inside the `if cfg.AdminUser != "" && cfg.AdminPass != ""` block), add a weak-password warning so it is visible in `docker logs`:

```go
	} else {
		log.Printf("admin user ensured: %s", cfg.AdminUser)
		if len(cfg.AdminPass) < 12 || cfg.AdminPass == "secret" {
			log.Printf("WARNING: weak admin password configured — set a strong FS_ADMIN_PASSWORD before exposing this host")
		}
	}
```

**Verify:**

```bash
grep -n 'secret' docker-compose.yml        # expect: NO output (exit 1)
cp .env.example .env && sed -i 's/change-me[^ ]*/x/' .env   # dev-only placeholder values
docker compose config --quiet              # expect: exit 0, no output
rm .env; docker compose config --quiet     # expect: ERROR mentioning FS_DB_PASSWORD (proves :? works); re-create .env afterwards
go build .                                  # expect: success
```

**Commit:** `git add -A && git commit -m "security: move credentials out of compose file into gitignored .env"`

---

### Task 2 — HSTS behind SecureCookies + TLS docs (F2) (5 min)

**RED first.** Create `security_test.go`:

```go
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
```

Run: `go test -run TestSecurityHeadersHSTSOnlyWhenSecure . 2>&1 | tail -3` → expect FAIL (`undefined: applySecurityHeaders`).

**GREEN.** In `routes.go`, refactor `securityHeaders()` to delegate to a testable function and add HSTS:

```go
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
```

(`net/http` is already imported in routes.go? If not, add it to the import block.)

**Docs.** Create `docs/TLS.md`:

````markdown
# TLS termination

FaceSearch speaks plain HTTP. For any deployment beyond localhost put a
reverse proxy in front and set `FS_SECURE_COOKIES=true` on the api service
(this makes session cookies `Secure` and enables HSTS).

## Caddy (automatic HTTPS)

```caddy
facesearch.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

## nginx

```nginx
server {
    listen 443 ssl http2;
    server_name facesearch.example.com;
    # ssl_certificate / ssl_certificate_key: your certs
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        client_max_body_size 512m;   # must exceed the zip upload cap
    }
}
```

Note: with `FS_SECURE_COOKIES=true`, plain-HTTP access to the app will not
work (Secure cookies are rejected) — that is intended.
````

**Verify:** `go test -run TestSecurityHeadersHSTSOnlyWhenSecure . 2>&1 | tail -2` → expect `ok`.

**Commit:** `git add -A && git commit -m "security: HSTS when SecureCookies; TLS termination docs"`

---

### Task 3 — Login timing equalization (F3) (5 min)

**RED.** Append to `security_test.go`:

```go
func TestLoginTimingEqualizer(t *testing.T) {
	// The dummy hash must be a valid argon2id PHC string so that failed
	// logins for unknown usernames burn the same CPU as known ones.
	if !VerifyPassword(dummyHash(), "anything") && false {
		t.Fatal("unreachable")
	}
	if got := VerifyPassword(dummyHash(), "anything"); got {
		t.Error("dummy hash must never verify a real password")
	}
	if dummyHash() == "" || len(dummyHash()) < 40 {
		t.Errorf("dummy hash looks wrong: %q", dummyHash()[:min(20, len(dummyHash()))])
	}
}
```

Run → expect FAIL (`undefined: dummyHash`).

**GREEN.** In `auth.go`, right after the `VerifyPassword` function (line ~59), add:

```go
// dummyHash is a precomputed argon2id hash used to equalize login timing for
// unknown usernames (prevents username enumeration via response-time deltas).
var dummyHash = func() string {
	h, err := hashPassword("timing-equalizer-dummy-value")
	if err != nil {
		panic(err) // crypto/rand failure at init is fatal anyway
	}
	return h
}()
```

Then in `LoginHandler` (lines 341-347), change:

```go
	err := db.Pool.QueryRow(`SELECT id, username, display_name, role, created_at, password_hash FROM users WHERE username=$1`, username).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.CreatedAt, &hash)
	if err != nil || !VerifyPassword(hash, password) {
```

to:

```go
	err := db.Pool.QueryRow(`SELECT id, username, display_name, role, created_at, password_hash FROM users WHERE username=$1`, username).
		Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.CreatedAt, &hash)
	if err != nil {
		VerifyPassword(dummyHash(), password) // burn equivalent time; result discarded
		db.Audit(sql.NullInt64{}, "login_failed", username, c.ClientIP())
		renderPage(c, 200, "login", gin.H{"Err": "bad_credentials"})
		return
	}
	if !VerifyPassword(hash, password) {
```

(keep the existing `db.Audit` + `renderPage` lines that followed the old combined branch — they now live in each of the two branches; do not duplicate the audit call).

**Verify:** `go test -run 'TestLoginTimingEqualizer|TestRegisterLoginSession' . 2>&1 | tail -2` → expect `ok`. (The integration test proves real logins still work.)

**Commit:** `git add -A && git commit -m "security: equalize login timing for unknown usernames"`

---

### Task 4 — Invalidate sessions on password change (F4) (5 min)

**RED.** Append to `integration_test.go`:

```go
func TestPasswordChangeInvalidatesSessions(t *testing.T) {
	u := itUniqueUser()
	cA := itRegister(t, u, "oldpass123", "Old Pass") // auto-logged-in session A
	cB := itLogin(t, u, "oldpass123")                // second live session B

	// change password using session A
	form := url.Values{"current_password": {"oldpass123"}, "new_password": {"newpass456"}, "confirm_password": {"newpass456"}}
	req, _ := http.NewRequest("POST", base+"/profile/password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", itCSRF(t, cA))
	resp, err := cA.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// session B must be dead: GET / redirects to /login
	r2, _ := http.Get(base + "/")
	defer r2.Body.Close()
	if r2.StatusCode == 200 {
		t.Fatalf("old session still valid after password change (status %d)", r2.StatusCode)
	}

	// new credentials work
	cC := itLogin(t, u, "newpass456")
	r3, _ := cC.Get(base + "/")
	if r3.StatusCode != 200 {
		t.Fatalf("login with new password failed: %d", r3.StatusCode)
	}
}
```

(Use the same `base` variable and imports — `net/url`, `strings`, `http` — that neighboring tests in this file already use; check the top of `integration_test.go` for the exact base-URL helper name, e.g. how `itLogin` builds requests, and mirror it.)

Run: `go test -run TestPasswordChangeInvalidatesSessions . 2>&1 | tail -3` → expect FAIL ("old session still valid after password change").

**GREEN.** In `auth.go` `ChangePasswordHandler`, after the successful `UPDATE users SET password_hash=...` line (line ~466), insert:

```go
	// A password change invalidates every live session for this user, so a
	// stolen cookie stops working immediately. The current session is included;
	// the user signs in again with the new password.
	db.Pool.Exec(`DELETE FROM sessions WHERE user_id=$1`, u.ID)
```

and replace the final redirect:

```go
	c.Redirect(http.StatusFound, "/profile?msg=password_ok")
```

with:

```go
	setSessionCookie(c, "", -1)
	c.Redirect(http.StatusFound, "/login?msg=password_changed")
```

**i18n.** `LoginPage` currently only reads `err`/`u`. In `auth.go` `LoginPage`, add a flash message: change the data map to include `"Msg": c.Query("msg")`, and in `web/templates/login.html` render it near the top of the form (follow the existing banner pattern used for `.Err`):

```html
{{if .Msg}}<div class="banner-ok">{{.L.T "password_changed"}}</div>{{end}}
```

Add key `password_changed` = `"Password changed. Please sign in again."` to `web/i18n/en.json`, a real Czech translation to `web/i18n/cs.json`, and the English text copied into all other 34 locale files (same convention as previous tasks — insert after an existing stable key, e.g. after `"bad_credentials"`). Then:

```bash
go test -run TestI18nKeyParity . 2>&1 | tail -2   # expect ok
```

**Verify:** `go test -run 'TestPasswordChangeInvalidatesSessions|TestRegisterLoginSession' . 2>&1 | tail -2` → expect `ok`.

**Commit:** `git add -A && git commit -m "security: password change invalidates all sessions"`

---

### Task 5 — Last-admin protection (F5) (5 min)

**RED.** Append to `integration_test.go`:

```go
func TestLastAdminProtected(t *testing.T) {
	// one and only admin, created directly in the DB (same pattern as TestAdminFeatures)
	admin := itUniqueUser()
	hash, _ := hashPassword("adminpass123")
	db.Pool.Exec(`INSERT INTO users (username,password_hash,display_name,role) VALUES ($1,$2,'IT Admin','admin')`, admin, hash)
	cA := itLogin(t, admin, "adminpass123")

	// demoting the last admin must be refused
	form := url.Values{"user_id": {fmt.Sprint(itUserID(t, admin))}, "role": {"user"}}
	req, _ := http.NewRequest("POST", base+"/admin/users/role", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", itCSRF(t, cA))
	resp, err := cA.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" || !strings.Contains(loc, "err=last_admin") {
		t.Fatalf("demoting the last admin was not refused (location %q)", loc)
	}

	// with a second admin present, demotion succeeds
	other := itUniqueUser()
	form2 := url.Values{"username": {other}, "password": {"otherpass123"}, "display_name": {"Second"}, "role": {"admin"}}
	req2, _ := http.NewRequest("POST", base+"/admin/users", strings.NewReader(form2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("X-CSRF-Token", itCSRF(t, cA))
	resp2, err := cA.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()

	form3 := url.Values{"user_id": {fmt.Sprint(itUserID(t, admin))}, "role": {"user"}}
	req3, _ := http.NewRequest("POST", base+"/admin/users/role", strings.NewReader(form3.Encode()))
	req3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req3.Header.Set("X-CSRF-Token", itCSRF(t, cA))
	resp3, err := cA.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	loc3 := resp3.Header.Get("Location")
	if strings.Contains(loc3, "err=") {
		t.Fatalf("demotion with two admins should succeed (location %q)", loc3)
	}
	var role string
	db.Pool.QueryRow(`SELECT role FROM users WHERE username=$1`, admin).Scan(&role)
	if role != "user" {
		t.Fatalf("role = %q, want user", role)
	}
}
```

Run → expect FAIL (demotion currently succeeds; location won't contain `err=last_admin`).

**GREEN.** In `admin.go`, add a helper after `adminStats()`:

```go
func countAdmins() int {
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM users WHERE role='admin'`).Scan(&n)
	return n
}
```

In `AdminSetRoleHandler`, after the role whitelist (line ~90-91 equivalent, i.e. right before `db.Pool.Exec(UPDATE ...)`), insert:

```go
	var targetRole string
	db.Pool.QueryRow(`SELECT role FROM users WHERE id=$1`, targetID).Scan(&targetRole)
	if targetRole == "admin" && role != "admin" && countAdmins() <= 1 {
		c.Redirect(http.StatusFound, "/admin?err=last_admin")
		return
	}
```

In `AdminDeleteUserHandler`, after the self-delete check (line ~129), insert:

```go
	var targetRole string
	db.Pool.QueryRow(`SELECT role FROM users WHERE id=$1`, targetID).Scan(&targetRole)
	if targetRole == "admin" && countAdmins() <= 1 {
		c.Redirect(http.StatusFound, "/admin?err=last_admin")
		return
	}
```

**i18n.** Add key `err_last_admin` = `"Cannot remove the last administrator"` to all 36 locale files (real Czech in cs.json; English copied elsewhere). Check how `web/templates/admin.html` renders `.Err` — it already maps err codes through i18n (grep for `err` in that file); if it uses a prefix pattern like `.L.P "admin_err" .Err`, name the key accordingly (`admin_err_last_admin`) to match what the template resolves. Run `go test -run TestI18nKeyParity . 2>&1 | tail -2` → expect ok.

**Verify:** `go test -run 'TestLastAdminProtected|TestAdminFeatures' . 2>&1 | tail -2` → expect `ok`.

**Commit:** `git add -A && git commit -m "security: protect the last admin from demotion/deletion"`

---

### Task 6 — Run containers as non-root (F6) (5 min)

**Dockerfile.api** — after the final `COPY schema.sql ./schema.sql` line, before `EXPOSE`, add:

```dockerfile
RUN groupadd -g 10001 fs && useradd -u 10001 -g fs -M -s /usr/sbin/nologin facesearch \
    && chown -R facesearch:fs /app
USER 10001:10001
```

**python_service/Dockerfile** — after the final `COPY python_service/ ./python_service/` (and models COPY), before `EXPOSE`, add:

```dockerfile
RUN useradd -u 10001 -M -s /usr/sbin/nologin facesearch && chown -R facesearch:facesearch /app
USER 10001:10001
```

**docker-compose.yml**, `api` service — add under the existing keys (e.g. after `container_name:`):

```yaml
    user: "10001:10001"
```

The api container writes to the `/data` bind mount (`./data`). The host directory is currently root-owned, so do a one-time ownership fix on the host (this is an operator step; also add it as a comment in docker-compose.yml above the volumes block):

```bash
sudo chown -R 10001:10001 data/
```

**Verify:**

```bash
docker compose build api python 2>&1 | tail -2        # expect both "Built"
# (terminal tool: background=true) docker compose up -d --force-recreate api python
sleep 6 && docker ps --format '{{.Names}}\t{{.Status}}' | grep facesearch   # all Up/healthy
docker exec facesearch-api id                          # expect: uid=10001(facesearch) gid=10001(fs)
docker exec facesearch-python id                       # expect: uid=10001(facesearch)
curl -s --max-time 5 http://localhost:8080/login | head -c 40   # expect HTML (app still serves)
```

Then confirm uploads still work end-to-end on the live stack (the bind mount is the risk): create a case and upload `test_images/faces_test.webp` via the UI or API, poll `/case/:id/status` until `ready`. If writes fail with permission errors, the `chown` step was missed.

**Commit:** `git add -A && git commit -m "security: run api and python containers as non-root uid 10001"`

---

### Task 7 — Misc hardening (F7, F8) (3 min)

**main.go line 132**, change:

```go
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second}
```

to:

```go
	// No global Read/Write timeout: uploads can be up to 512 MB and must not
	// be cut off on slow links. IdleTimeout reclaims idle keep-alive conns.
	srv := &http.Server{Addr: ":" + cfg.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
```

**.gitignore**: replace `data/uploads/` with `data/`.

**Verify:** `go build . && go test -run TestBootSmoke . 2>&1 | tail -2` → expect ok. `grep -n '^data' .gitignore` → shows `data/`.

**Commit:** `git add -A && git commit -m "security: server IdleTimeout; ignore whole data dir"`

---

### Task 8 — Full verification & deploy (5 min)

```bash
gofmt -l *.go                      # expect: no output
go test -count=1 . 2>&1 | tail -3  # expect: ok facesearch ~20-25s, NO "SKIP integration tests" line
docker compose build api python    # (Task 6 may have already built)
# background=true: docker compose up -d --force-recreate api python
sleep 6 && curl -s http://localhost:8080/login | head -c 40   # expect HTML
```

Browser smoke test (one pass): log in as the admin from `.env`, open `/admin` (renders, no error), create a case, upload `test_images/faces_test.webp`, wait for status `ready`. Confirm `docker logs facesearch-api 2>&1 | grep -i warning` shows only the expected weak-password warning if your dev `.env` still uses short placeholder values.

## Tests / validation summary

| Task | RED evidence | GREEN command (expect `ok`) |
|------|--------------|------------------------------|
| 2 | `undefined: applySecurityHeaders` | `go test -run TestSecurityHeadersHSTSOnlyWhenSecure .` |
| 3 | `undefined: dummyHash` | `go test -run 'TestLoginTimingEqualizer\|TestRegisterLoginSession' .` |
| 4 | "old session still valid after password change" | `go test -run 'TestPasswordChangeInvalidatesSessions\|TestRegisterLoginSession' .` |
| 5 | demotion location lacks `err=last_admin` | `go test -run 'TestLastAdminProtected\|TestAdminFeatures' .` |
| 1,6,7 | n/a (config/deploy) | commands listed in each task + full suite at Task 8 |

Every i18n-touching task must also pass `go test -run TestI18nKeyParity .`.

## Risks, tradeoffs, open questions

- **Non-root + bind mount (Task 6)**: the one-time `sudo chown -R 10001:10001 data/` is an operator step; on a fresh host without it, uploads fail with permission errors. Alternative if sudo isn't available: run api with `user:` omitted and rely only on the python container being non-root — but that leaves F6 half-fixed; prefer doing the chown.
- **HSTS (Task 2)** is emitted only when `FS_SECURE_COOKIES=true`, so plain-HTTP dev setups are unaffected. The repo contains no TLS termination itself — operators must add Caddy/nginx per `docs/TLS.md`. Open question: which proxy the deployment will use; both snippets are provided.
- **Timing equalization (Task 3)** adds one argon2id evaluation (~50–100 ms) to every failed login for an unknown username. That is intentional and already bounded by the 5/10-min per IP+username limiter. No timing assertion in tests (flaky); correctness of the dummy hash is asserted instead.
- **Session invalidation (Task 4)** logs out ALL devices on password change — standard behavior, but note it for users with multiple sessions.
- **Open registration stays public** by design (officers self-register with their 6-digit ID). If that should be restricted later (admin approval flow), that is a separate feature decision, not part of this plan.
- **Python service has no auth** — acceptable because it is on the internal compose network only (no host port mapping); any container on that network can reach it. Adding a shared-secret header would be defense-in-depth; skipped per YAGNI. Revisit if more services join the compose network.
- **183 MB of model weights in git** (`models/buffalo_l/`) bloats every clone and the Docker build context. Not a vulnerability (weights are public InsightFace releases). Optional follow-up: move to Git LFS or download at build time — out of scope here.
- Rate limiters are in-memory per process; fine for this single-instance deployment, would need Redis if ever scaled horizontally.
