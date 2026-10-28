# Plan: FaceSearch Go backend — integration/E2E test suite + bug fixes

Date: 2026-10-28 · Workspace: /home/parrot/Documents/face_search

## Goal

Make the existing Go backend (web UI + REST API) provably correct end-to-end by adding a
gated integration test suite that runs against the real pgvector Postgres container and the
real Python pipeline service, fixing any bugs it exposes — without touching cybersecurity
features.

## Current context / assumptions

Verified facts (trust these; do not re-derive):

**The backend is already implemented.** Do NOT rewrite handlers. This phase is *test + fix*,
not build-from-scratch. Files and what they contain:
- `main.go` — config (`loadConfig`, env-driven), startup, applies `schema.sql`, starts the
  worker pool, bootstraps admin when `FS_ADMIN_*` set. Package-level globals: `cfg Config`,
  `db *DB`, `tmpl *template.Template`, `i18n *I18nStore`, `workers *WorkerPool`.
- `routes.go` — all routes. Web UI under session auth (`requireAuth`), admin under
  `requireAdmin`, REST API v1 under Bearer-token auth (`apiAuth`) at `/api/v1/...`.
- `auth.go` — argon2id hashing, DB-backed sessions, login/register/logout (rate-limited),
  profile (password change + API token create/revoke), `bootstrapAdmin`.
- `cases.go` — case CRUD, sharing/unsharing, image serving (`/img/:id`, `/probe/:id`),
  delete-with-file-cleanup. **Contains a bug in `canAccessCase` (see Task 9).**
- `upload.go` — zip + multi-file ingestion with size caps, stores files on disk under
  `data/uploads/<caseID>/<uuid>.<ext>` (NOT base64 in DB), registers `images` rows, enqueues
  the goroutine worker pool. Worker calls Python `/pipeline`, persists faces to pgvector via
  `vecLiteral`. `RecoverStuckCases` re-processes on restart.
- `search.go` — search runs using pgvector cosine distance (`<=>`) with an HNSW index, face
  tagging. Shared by web + API.
- `api.go` — Bearer-token auth (sha256 of token stored) + REST handlers: `/me`, cases CRUD,
  upload, faces, searches, tags, stats.
- `admin.go` — admin user add/delete/role-change, stats, audit log.
- `db.go` — pgx pool, `ApplySchema`, `vecLiteral`/`parseVecText`.
- `schema.sql` — full pgvector schema (users, sessions, api_tokens, cases, case_shares,
  images, faces(vector(512)+HNSW), face_tags, probe_images, search_runs, search_hits, audit).

**Environment (already up):**
- Go at `/usr/local/go/bin` (NOT on default PATH — use `export PATH=$PATH:/home/parrot/.local/go/bin` is WRONG; the real path is `/usr/local/go/bin`). Use:
  `export PATH=$PATH:/usr/local/go/bin`.
- Postgres 16 + pgvector running in docker container **`face_search_pg`** (image
  `pgvector/pgvector:pg16`) on host port 5432. DB `face_search`, user `face_search`,
  password `secret`. Schema already applied; current rows: users=2, cases=2, images=6, faces=0
  (the 6 images are pre-Python-fix leftovers with no extracted faces).
- Python pipeline service code is FIXED and unit-tested (previous phase) in
  `python_service/main.py`, interpreter `/home/parrot/miniconda3/envs/face_search/bin/python`.
  **BUT the process currently listening on :8001 (pid ~191611) is the OLD broken build** —
  its `/pipeline` returns HTTP 500. It must be restarted with the fixed code before E2E works.
- Test images: `test_images/faces_test.webp` (740×426, **5 faces**) and
  `test_images/face_to_identify.webp` (76×73, **1 face**). Ground-truth face counts for these
  two files are 5 and 1 respectively.

**Known bug to be caught + fixed (Task 9):** `canAccessCase` in `cases.go:17-28`:
```go
db.Pool.QueryRow(`SELECT count(*) FROM cases WHERE id=$1 AND owner_id=$2
    UNION ALL SELECT 1 FROM case_shares WHERE case_id=$1 AND user_id=$2`, ...).Scan(&n)
ok := n > 0
```
`QueryRow.Scan` reads only the FIRST row of a `UNION ALL`. For a non-owner who has a share,
the first row is the `count(*)` = 0, so access is wrongly denied. Sharing is broken for
non-owners. The integration test in Task 9 will fail until this is fixed.

**Verified handler contracts (read from source — tests assert exactly these):**
- Usernames must match `^[0-9]{6}$` (`auth.go:190 usernameRe`); passwords ≥ 8 chars.
- Rate limits (`auth.go:166-169`): `registerLimiter` = **3 attempts per IP per hour** (every
  attempt, even rejected ones, consumes budget — `Allow()` records before validation runs);
  `loginLimiter` = 5 per 10 min per ip+username. Consequence: only Task 4 may call `/register`
  (it uses exactly 3 attempts). All other tests create users via the `itNewUser` helper
  (direct DB insert + real `/login`).
- `POST /register {username,password,password2,display_name}` → success: **302** to `/` with a
  session cookie set (auto-login); validation failure: **200** rendered error page.
- `POST /login {username,password}` → success: **302** to `/` + cookie; wrong credentials:
  **200** rendered page (NOT a redirect — so never expect 302 for a bad login).
- Unauthenticated GET on any session route → **302** to `/login` (`requireAuth`, auth.go:198);
  non-admin GET `/admin` → **403** (`requireAdmin`, auth.go:221).
- `POST /cases {title,description}` → **302** to `/case/<id>` (cases.go:113). New cases start
  with status `'processing'` (schema.sql default) and only become `'ready'` after an upload is
  processed.
- `POST /case/:id/share {username}` → success **302** to `/case/<id>`; unknown username → 302
  with `?share_err=not_found`. `GET /case/:id` without access → **403** (cases.go:145).
- API auth (`apiAuth`, api.go:18-47): header `Authorization: Bearer <raw>`; the DB stores
  sha256(raw) hex. Missing/invalid/expired token → **401**.
- `POST /api/v1/cases/:id/images` — multipart form field name is **`files`** (one `.zip` or
  many images; allowed exts: .jpg .jpeg .png .webp .bmp, upload.go:29) → **202**
  `{accepted, status:"processing"}`. Files are stored on disk as
  `<DataDir>/uploads/<caseID>/<randomhex16><ext>` (upload.go:303-304); `removeCaseFiles`
  deletes that whole dir on case delete (cases.go:304).
- Worker pool: the package-level **global** `workers` is what `ingestMultipart` (upload.go:331)
  and probe search (search.go:130) call — a test harness MUST assign to that global, not a local.
  `finalizeCase` sets case status `'ready'` once every image has non-NULL width (upload.go:198).
- `POST /api/v1/searches` JSON `{case_ids:[...], query_face_id | probe_b64, top_k}` → **201**
  `{run_id, hit_count}`. Hit score = `1 - cosine_distance`, so a face searching itself scores ≈1.0
  (search.go:177-190).
- `DELETE /api/v1/cases/:id` (owner or admin) → **200** `{deleted:true}` after rows + files gone.
- Admin add user: `POST /admin/users {username,password,display_name,role}` → success **302** to
  `/admin?msg=user_ok`; failure → 302 with `?err=<key>` (admin.go:113/117).

**Conventions:**
- Tests live in package `main` (same package as handlers) so they can set the globals and
  call helpers directly.
- Integration tests are GATED: if Postgres or Python is unreachable, print a SKIP line and
  exit 0, so plain `go test ./...` stays green on machines without the stack. Run them with
  deps up (they will be).
- Frequent commits: one per task.

## Architecture / proposed approach

Add ONE integration harness file (`integration_test.go`) whose `TestMain` wires the real
Postgres DSN + Python URL into the package globals, applies the schema, starts the worker
pool, and serves the real gin router on an `httptest.Server`. A set of small helper functions
(register/login/create-case/upload-zip/wait-ready) drive each feature test. Each feature gets
a focused test that asserts DB state (face counts, bbox format `[x,y,w,h]`, 512-d embeddings,
files-on-disk-not-base64) and HTTP status codes. Where a test goes red because of a real bug
(sharing), fix the handler minimally and re-run to green. Add `docker-compose.yml` so the
pgvector container is reproducible.

## Step-by-step tasks

Set once in your shell (every task assumes this):
```bash
cd /home/parrot/Documents/face_search
export PATH=$PATH:/usr/local/go/bin
PY=/home/parrot/miniconda3/envs/face_search/bin/python
```

---

### Task 1 — Restart the FIXED Python service on :8001 (2 min)

The old broken process must be replaced so Go's `callPython` gets working responses.

```bash
# find and kill the stale uvicorn on 8001
pkill -f "uvicorn main:app --host 127.0.0.1 --port 8001" || true
sleep 1
cd /home/parrot/Documents/face_search/python_service
nohup $PY -m uvicorn main:app --host 127.0.0.1 --port 8001 > /tmp/fs_py.log 2>&1 &
sleep 6
curl -s localhost:8001/health
```

Expected output of the curl (models_loaded must be true):
```json
{"status":"ok","detector":"insightface SCRFD (det_10g)","embedder":"ArcFace ResNet-50 (w600k_r50, 512-d)","models_loaded":true}
```

Then confirm `/pipeline` no longer 500s:
```bash
B64=$(base64 -w0 ../test_images/face_to_identify.webp)
curl -s localhost:8001/pipeline -H 'Content-Type: application/json' \
  -d "{\"image_b64\":\"$B64\"}" | $PY -c "import json,sys; d=json.load(sys.stdin); print('faces',len(d['faces']),'emb_dim',len(d['faces'][0]['embedding']))"
```
Expected: `faces 1 emb_dim 512`. If you still get a 500 or empty body, the old process is
still bound — re-run pkill and confirm with `ss -tlnp | grep 8001` that the new pid owns it.

---

### Task 2 — Add docker-compose.yml for the pgvector container (3 min)

Create `docker-compose.yml` at repo root:

```yaml
services:
  db:
    image: pgvector/pgvector:pg16
    container_name: face_search_pg
    environment:
      POSTGRES_USER: face_search
      POSTGRES_PASSWORD: ***
      POSTGRES_DB: face_search
    ports:
      - "5432:5432"
    volumes:
      - fs_pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U face_search -d face_search"]
      interval: 5s
      timeout: 3s
      retries: 10

volumes:
  fs_pgdata:
```

The container `face_search_pg` is ALREADY running with data — do NOT tear it down. Verify the
compose file matches reality and that the DB is reachable + schema present (read-only):

```bash
docker compose config --quiet && echo "compose OK"
PGPASSWORD=*** psql -h localhost -U face_search -d face_search \
  -tAc "SELECT extname FROM pg_extension WHERE extname='vector';
        SELECT count(*) FROM information_schema.tables WHERE table_name IN ('users','cases','images','faces');"
```

Expected: `compose OK` then `vector` and `4`. (If the live container was started differently,
the compose file is for fresh environments; note any mismatch in your summary but keep the
running one.) No commit yet — this file ships with Task 3's first test commit.

---

### Task 3 — Integration harness + boot smoke test (RED→GREEN) (5 min)

Create `integration_test.go` with EXACTLY this content:

```go
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	httptest "net/http/httptest"
)

var itBase string

func newTestServer(h http.Handler) *httptest.Server { return httptest.NewServer(h) }

// depsReachable probes Postgres and the Python service with short timeouts.
func depsReachable(dsn, pyURL string) (bool, bool) {
	dbOK := false
	if p, err := sql.Open("pgx", dsn); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		dbOK = p.PingContext(ctx) == nil
		cancel()
		p.Close()
	}
	pyOK := false
	c := http.Client{Timeout: 3 * time.Second}
	if resp, err := c.Get(pyURL + "/health"); err == nil {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		pyOK = resp.StatusCode == 200 && strings.Contains(string(b), `"models_loaded":true`)
	}
	return dbOK, pyOK
}

func TestMain(m *testing.M) {
	dsn := envOr("FS_TEST_DSN", "postgres://face_search:***@localhost:5432/face_search?sslmode=disable")
	pyURL := strings.TrimRight(envOr("FS_PY_URL", "http://127.0.0.1:8001"), "/")

	dbOK, pyOK := depsReachable(dsn, pyURL)
	if !dbOK || !pyOK {
		fmt.Printf("SKIP integration tests (postgres=%v python=%v)\n", dbOK, pyOK)
		os.Exit(0)
	}

	dataDir, err := os.MkdirTemp("", "fs-it-*")
	if err != nil {
		panic(err)
	}

	gin.SetMode(gin.TestMode)
	cfg = Config{DSN: dsn, PythonURL: pyURL, DataDir: dataDir,
		TemplatesDir: "./web/templates", I18nDir: "./web/i18n", StaticDir: "./web/static",
		SessionDays: 30, CSRFHours: 24, Workers: 3}

	db, err = OpenDB(dsn)
	if err != nil {
		panic(err)
	}
	if err := db.ApplySchema("./schema.sql"); err != nil {
		panic(err)
	}
	i18n, err = LoadI18n(cfg.I18nDir)
	if err != nil {
		panic(err)
	}
	tmpl, err = loadTemplates(cfg.TemplatesDir, i18n)
	if err != nil {
		panic(err)
	}
	// IMPORTANT: assign to the package-level GLOBAL `workers` (declared in main.go) —
	// ingestMultipart (upload.go:331) and probe search (search.go:130) call workers.* on it.
	// A local variable here would leave the global nil and uploads would panic.
	workers = NewWorkerPool(db, cfg.PythonURL, cfg.Workers)
	workers.Start()

	srv := newTestServer(newRouter())
	itBase = srv.URL

	code := m.Run()
	// NOTE: no defers in TestMain — os.Exit skips them. Tear down explicitly after the run.
	srv.Close()
	db.Close()
	os.RemoveAll(dataDir)
	os.Exit(code)
}

// ---- helpers (used by all feature tests) ----

func itRegister(t *testing.T, username, password, display string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	form := url.Values{"username": {username}, "password": {password},
		"password2": {password}, "display_name": {display}}
	resp, err := c.PostForm(itBase+"/register", form)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("register status=%d (want 302)", resp.StatusCode)
	}
	return c
}

func itLogin(t *testing.T, username, password string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second}
	form := url.Values{"username": {username}, "password": {password}}
	resp, err := c.PostForm(itBase+"/login", form)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("login status=%d (want 302)", resp.StatusCode)
	}
	return c
}

// itNewUser creates a user DIRECTLY in the DB (argon2 hash) and returns an already-logged-in
// client plus the username. Use this for every test that is NOT about registration: /register
// is rate-limited to 3 attempts per IP per hour (auth.go registerLimiter), and one `go test`
// run performs ~10 registrations from 127.0.0.1, so only Task 4 may use the real endpoint.
func itNewUser(t *testing.T, display string) (*http.Client, string) {
	t.Helper()
	u := itUniqueUser(t)
	hash, err := hashPassword("password123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(`INSERT INTO users (username, password_hash, display_name) VALUES ($1,$2,$3)`,
		u, hash, display); err != nil {
		t.Fatal(err)
	}
	return itLogin(t, u, "password123"), u
}

// itCreateCase posts to the web endpoint and returns the new case id from the redirect.
func itCreateCase(t *testing.T, c *http.Client, title string) string {
	t.Helper()
	form := url.Values{"title": {title}, "description": {"it"}}
	resp, err := c.PostForm(itBase+"/cases", form)
	if err != nil {
		t.Fatalf("create case: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/case/") {
		t.Fatalf("create case redirect=%q (want /case/<id>)", loc)
	}
	return strings.TrimPrefix(loc, "/case/")
}

// itBuildZip builds an in-memory zip from name->bytes entries.
func itBuildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	zw.Close()
	return buf.Bytes()
}

// itUploadZip posts a zip to the API upload endpoint using Bearer auth.
func itUploadZip(t *testing.T, token string, caseID string, zipBytes []byte) int {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "batch.zip")
	fw.Write(zipBytes)
	mw.Close()
	req, _ := http.NewRequest("POST", itBase+"/api/v1/cases/"+caseID+"/images", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// itWaitReady polls the DB until the case is 'ready' (or times out), returns face count.
func itWaitReady(t *testing.T, caseID string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var status string
		var faces int
		db.Pool.QueryRow(`SELECT status FROM cases WHERE id=$1`, caseID).Scan(&status)
		if status == "ready" || status == "error" {
			db.Pool.QueryRow(`SELECT count(*) FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1`, caseID).Scan(&faces)
			return faces
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("case %s not ready within %v", caseID, timeout)
	return 0
}

// itAPIToken creates a raw Bearer token directly in the DB for user id and returns it.
func itAPIToken(t *testing.T, userID int64) string {
	t.Helper()
	raw := "fsk_" + randomHex(32)
	sum := sha256sum(raw)
	_, err := db.Pool.Exec(`INSERT INTO api_tokens (user_id, name, token_hash) VALUES ($1,'it',$2)`,
		userID, sum)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func sha256sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// itUserID looks up a user id by username.
func itUserID(t *testing.T, username string) int64 {
	t.Helper()
	var id int64
	if err := db.Pool.QueryRow(`SELECT id FROM users WHERE username=$1`, username).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// itUniqueUser returns a fresh 6-digit username not yet in the DB.
func itUniqueUser(t *testing.T) string {
	t.Helper()
	for i := 0; i < 100; i++ {
		u := fmt.Sprintf("%06d", (time.Now().UnixNano()/1e6+int64(i*7919))%1_000_000)
		var n int
		db.Pool.QueryRow(`SELECT count(*) FROM users WHERE username=$1`, u).Scan(&n)
		if n == 0 {
			return u
		}
	}
	t.Fatal("could not find unique username")
	return ""
}

// TestBootSmoke proves the harness wired globals + router correctly.
func TestBootSmoke(t *testing.T) {
	resp, err := http.Get(itBase + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "password") {
		t.Fatalf("/login status=%d len=%d (want 200 + login form)", resp.StatusCode, len(b))
	}
}
```

The import block above is complete and every import is used by this file as written — copy it
verbatim, do not add or remove anything in this task. (Task 8 will add `"encoding/base64"` to
this same import block when its test lands.)

Run:
```bash
go test -run TestBootSmoke ./... 2>&1 | tail -5
```
Expected (GREEN): `ok  	facesearch	~3s` with `--- PASS: TestBootSmoke`. If you get a compile
error, fix imports only — do not change handler code.

Commit:
```bash
git add docker-compose.yml integration_test.go
git commit -m "test: integration harness + boot smoke; add pgvector docker-compose"
```

---

### Task 4 — Registration + login + session (TDD) (5 min)

This is the ONLY test allowed to hit `/register` (rate limit: 3 attempts/IP/hour, and each
attempt — even a rejected one — consumes budget). It uses exactly 3: two rejected, one success.

Append to `integration_test.go`:

```go
func TestRegisterLoginSession(t *testing.T) {
	// --- registration validation (2 of the 3 allowed /register attempts) ---
	jar0, _ := cookiejar.New(nil)
	c0 := &http.Client{Jar: jar0, Timeout: 30 * time.Second}

	// bad username format ("abc" is not 6 digits) -> 200 error page, no user row
	r1, err := c0.PostForm(itBase+"/register", url.Values{
		"username": {"abc"}, "password": {"password123"}, "password2": {"password123"}})
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r1.Body)
	r1.Body.Close()
	if r1.StatusCode == http.StatusFound {
		t.Fatalf("bad-username register got 302 (should be rejected)")
	}

	// short password -> 200 error page, no user row
	r2, err := c0.PostForm(itBase+"/register", url.Values{
		"username": {"123456"}, "password": {"short"}, "password2": {"short"}})
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r2.Body)
	r2.Body.Close()
	if r2.StatusCode == http.StatusFound {
		t.Fatalf("short-password register got 302 (should be rejected)")
	}

	var rejected int
	db.Pool.QueryRow(`SELECT count(*) FROM users WHERE username IN ('abc','123456')`).Scan(&rejected)
	if rejected != 0 {
		t.Fatalf("%d rejected usernames exist in DB", rejected)
	}

	// --- successful registration (3rd attempt): 302 + auto-login session cookie ---
	u := itUniqueUser(t)
	c := itRegister(t, u, "password123", "IT User") // expects 302 internally
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM users WHERE username=$1`, u).Scan(&n)
	if n != 1 {
		t.Fatalf("registered user row missing (count=%d)", n)
	}
	resp, err := c.Get(itBase + "/") // auto-logged-in: dashboard must be 200
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard after register status=%d (want 200)", resp.StatusCode)
	}

	// --- wrong password must NOT create a session (raw POST: itLogin would fatal on non-302) ---
	jarBad, _ := cookiejar.New(nil)
	cBad := &http.Client{Jar: jarBad, Timeout: 30 * time.Second}
	rb, err := cBad.PostForm(itBase+"/login", url.Values{"username": {u}, "password": {"wrongpass99"}})
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, rb.Body)
	rb.Body.Close()
	if rb.StatusCode == http.StatusFound {
		t.Fatalf("bad login got 302 (session created for wrong password)")
	}
	rb2, _ := cBad.Get(itBase + "/") // unauthenticated -> bounced to /login
	io.Copy(io.Discard, rb2.Body)
	rb2.Body.Close()
	if rb2.StatusCode != http.StatusFound {
		t.Fatalf("unauth dashboard status=%d (want 302 to /login)", rb2.StatusCode)
	}

	// --- correct password works ---
	good := itLogin(t, u, "password123") // expects 302 internally
	resp3, _ := good.Get(itBase + "/")
	io.Copy(io.Discard, resp3.Body)
	resp3.Body.Close()
	if resp3.StatusCode != 200 {
		t.Fatalf("good login dashboard status=%d (want 200)", resp3.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u) // cascades sessions/tokens/cases
}
```

Run: `go test -run TestRegisterLoginSession ./... 2>&1 | tail -5`
Expected: `--- PASS: TestRegisterLoginSession`. Commit:
`git add integration_test.go && git commit -m "test: registration + login + session"`

---

### Task 5 — Case create (web) + list (TDD) (3 min)

Append:

```go
func TestCaseCreateAndList(t *testing.T) {
	c, u := itNewUser(t, "IT Case")
	caseID := itCreateCase(t, c, "IT case "+u)
	// row exists, owned by the creator (status stays 'processing' until an upload happens)
	var owner int64
	db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner)
	if owner != itUserID(t, u) {
		t.Fatalf("case owner=%d (want %d)", owner, itUserID(t, u))
	}
	// dashboard lists it for the owner
	resp, _ := c.Get(itBase + "/")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "IT case "+u) {
		t.Fatalf("dashboard missing new case (status=%d)", resp.StatusCode)
	}
	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestCaseCreateAndList ./... 2>&1 | tail -5` → PASS. Commit:
`git commit -am "test: case create + list"`

---

### Task 6 — CORE E2E: zip upload → async extraction → pgvector embeddings (TDD) (5 min)

This is the money test. It proves Go→Python→pgvector and on-disk storage (not base64).

Append:

```go
func TestZipUploadExtractEmbed(t *testing.T) {
	c, u := itNewUser(t, "IT E2E")
	caseID := itCreateCase(t, c, "IT e2e "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, err := os.ReadFile("test_images/faces_test.webp")      // 5 faces
	if err != nil {
		t.Fatal(err)
	}
	single, err := os.ReadFile("test_images/face_to_identify.webp") // 1 face
	if err != nil {
		t.Fatal(err)
	}
	zb := itBuildZip(t, map[string][]byte{
		"faces_test.webp": multi, "face_to_identify.webp": single,
	})

	statusCode := itUploadZip(t, tok, caseID, zb)
	if statusCode != http.StatusAccepted { // 202 processing
		t.Fatalf("upload status=%d (want 202)", statusCode)
	}

	faces := itWaitReady(t, caseID, 90*time.Second)
	if faces != 6 { // 5 + 1 ground truth
		t.Fatalf("extracted %d faces (want 6 = 5+1)", faces)
	}

	// images got width/height set by the pipeline (proves Python ran per image)
	var nullDims int
	db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1 AND (width IS NULL OR height IS NULL)`, caseID).Scan(&nullDims)
	if nullDims != 0 {
		t.Fatalf("%d images missing width/height after processing", nullDims)
	}

	// every face has a positive [x,y,w,h] bbox and a 512-d embedding
	var badBBox, shortEmb int
	db.Pool.QueryRow(`SELECT count(*) FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1
		AND (f.bbox_w<=0 OR f.bbox_h<=0)`, caseID).Scan(&badBBox)
	if badBBox != 0 {
		t.Fatalf("%d faces with non-positive bbox w/h", badBBox)
	}
	db.Pool.QueryRow(`SELECT count(*) FROM faces WHERE image_id IN (SELECT id FROM images WHERE case_id=$1)
		AND array_length(embedding,1) <> 512`, caseID).Scan(&shortEmb)
	if shortEmb != 0 {
		t.Fatalf("%d embeddings not 512-d", shortEmb)
	}

	// files are on disk under the UUID-named dir; DB stores stored_name (not base64 bytes)
	dir := cfg.DataDir + "/uploads/" + caseID
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("expected 2 stored files in %s, got %d", dir, len(entries))
	}
	var stored string
	db.Pool.QueryRow(`SELECT stored_name FROM images WHERE case_id=$1 LIMIT 1`, caseID).Scan(&stored)
	if _, err := os.Stat(dir + "/" + stored); err != nil {
		t.Fatalf("stored file missing on disk: %v", err)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(dir)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestZipUploadExtractEmbed ./... 2>&1 | tail -8`
Expected (GREEN, ~5-20s): `--- PASS: TestZipUploadExtractEmbed`. If it fails on face count or
dims, the Python service is likely still the old build — re-check Task 1. Commit:
`git commit -am "test: E2E zip upload -> extraction -> pgvector embeddings"`

---

### Task 7 — Multi-file (folder) upload path (TDD) (3 min)

Append (exercises the non-zip branch of `ingestMultipart`, field "files" with several images):

```go
func TestMultiFileUpload(t *testing.T) {
	c, u := itNewUser(t, "IT Multi")
	caseID := itCreateCase(t, c, "IT multi "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")
	single, _ := os.ReadFile("test_images/face_to_identify.webp")

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for name, data := range map[string][]byte{"a.webp": multi, "b.webp": single} {
		fw, _ := mw.CreateFormFile("files", name)
		fw.Write(data)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", itBase+"/api/v1/cases/"+caseID+"/images", &body)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("multi upload status=%d (want 202)", resp.StatusCode)
	}
	faces := itWaitReady(t, caseID, 90*time.Second)
	if faces != 6 {
		t.Fatalf("multi-file extracted %d faces (want 6)", faces)
	}
	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestMultiFileUpload ./... 2>&1 | tail -5` → PASS. Commit:
`git commit -am "test: multi-file (folder) upload path"`

---

### Task 8 — Search by face + search by probe (pgvector cosine) (TDD) (4 min)

First, add `"encoding/base64"` to the import block in `integration_test.go` (it is used only by
this test; Go refuses to compile unused imports). Then append:

```go
func TestSearchByFaceAndProbe(t *testing.T) {
	c, u := itNewUser(t, "IT Search")
	caseID := itCreateCase(t, c, "IT search "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp") // 5 faces to search within
	zb := itBuildZip(t, map[string][]byte{"faces_test.webp": multi})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}
	itWaitReady(t, caseID, 90*time.Second)

	// pick one stored face as the query
	var qFace string
	db.Pool.QueryRow(`SELECT f.id FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1 LIMIT 1`, caseID).Scan(&qFace)

	// search by existing face id via API
	payload := fmt.Sprintf(`{"case_ids":["%s"],"query_face_id":"%s","top_k":5}`, caseID, qFace)
	req, _ := http.NewRequest("POST", itBase+"/api/v1/searches", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		RunID    string `json:"run_id"`
		HitCount int    `json:"hit_count"`
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.RunID == "" {
		t.Fatalf("search create status=%d run=%q", resp.StatusCode, created.RunID)
	}
	// a face searching itself must be a top hit (cosine ~1.0 => high score)
	var topScore float64
	db.Pool.QueryRow(`SELECT max(score) FROM search_hits WHERE run_id=$1`, created.RunID).Scan(&topScore)
	if topScore < 0.9 {
		t.Fatalf("self-search top score=%.3f (want >=0.9)", topScore)
	}

	// search by a fresh probe image (the single-face photo) — must create a run + hits
	single, _ := os.ReadFile("test_images/face_to_identify.webp")
	payload = fmt.Sprintf(`{"case_ids":["%s"],"probe_b64":"%s","top_k":5}`,
		caseID, base64.StdEncoding.EncodeToString(single))
	req2, _ := http.NewRequest("POST", itBase+"/api/v1/searches", strings.NewReader(payload))
	req2.Header.Set("Authorization", "Bearer "+tok)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	var created2 struct{ RunID string `json:"run_id"` }
	io.Copy(io.Discard, resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated || created2.RunID == "" {
		t.Fatalf("probe search status=%d", resp2.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestSearchByFaceAndProbe ./... 2>&1 | tail -8` → PASS. Commit:
`git commit -am "test: search by face + probe (pgvector cosine)"`

---

### Task 9 — Case sharing (RED → fix bug → GREEN) (5 min)

This test is EXPECTED to fail first because of the `canAccessCase` bug, then pass after the
fix. Append the test:

```go
func TestShareCaseWithUser(t *testing.T) {
	cOwner, owner := itNewUser(t, "IT Owner")
	caseID := itCreateCase(t, cOwner, "IT shared "+owner)

	// friend is created + logged in via the helper (already authenticated client returned)
	cFriend, friend := itNewUser(t, "IT Friend")

	// owner shares the case with friend via web endpoint
	form := url.Values{"username": {friend}}
	resp, err := cOwner.PostForm(itBase+"/case/"+caseID+"/share", form)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("share status=%d (want 302)", resp.StatusCode)
	}

	// friend must be able to open the shared case (200 with title; pre-fix this is 403)
	r2, err := cFriend.Get(itBase + "/case/" + caseID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r2.Body)
	r2.Body.Close()
	if r2.StatusCode != 200 || !strings.Contains(string(body), "IT shared "+owner) {
		t.Fatalf("shared case access status=%d (want 200 with title)", r2.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username IN ($1,$2)`, owner, friend)
}
```

Run: `go test -run TestShareCaseWithUser ./... 2>&1 | tail -8`
Expected (RED): FAIL with a message like `shared case access status=403 ...`. This confirms the
bug. Do NOT commit yet.

Now fix `canAccessCase` in `cases.go`. Replace this block:
```go
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM cases WHERE id=$1 AND owner_id=$2
		UNION ALL SELECT 1 FROM case_shares WHERE case_id=$1 AND user_id=$2`, caseID, userID).Scan(&n)
	ok := n > 0
```
with:
```go
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM (
			SELECT 1 FROM cases WHERE id=$1 AND owner_id=$2
			UNION ALL
			SELECT 1 FROM case_shares WHERE case_id=$1 AND user_id=$2) x`, caseID, userID).Scan(&n)
	ok := n > 0
```

Re-run: `go test -run TestShareCaseWithUser ./... 2>&1 | tail -5` → PASS. Commit both files:
```bash
git add cases.go integration_test.go
git commit -m "fix: shared-case access check (count over union); add sharing test"
```

---

### Task 10 — Case deletion cascades rows + removes files (TDD) (4 min)

Append:

```go
func TestCaseDeleteCascades(t *testing.T) {
	c, u := itNewUser(t, "IT Del")
	caseID := itCreateCase(t, c, "IT delete "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")
	zb := itBuildZip(t, map[string][]byte{"faces_test.webp": multi})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}
	itWaitReady(t, caseID, 90*time.Second)

	dir := cfg.DataDir + "/uploads/" + caseID
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("expected upload dir before delete: %v", err)
	}

	// delete via API (owner token)
	req, _ := http.NewRequest("DELETE", itBase+"/api/v1/cases/"+caseID, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("delete status=%d (want 200)", resp.StatusCode)
	}

	var casesN, imagesN, facesN int
	db.Pool.QueryRow(`SELECT count(*) FROM cases WHERE id=$1`, caseID).Scan(&casesN)
	db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1`, caseID).Scan(&imagesN)
	db.Pool.QueryRow(`SELECT count(*) FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1`, caseID).Scan(&facesN)
	if casesN != 0 || imagesN != 0 || facesN != 0 {
		t.Fatalf("rows survived delete: cases=%d images=%d faces=%d", casesN, imagesN, facesN)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("upload dir still exists after delete")
	}
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestCaseDeleteCascades ./... 2>&1 | tail -5` → PASS. Commit:
`git commit -am "test: case deletion cascades rows + removes files"`

---

### Task 11 — Admin features + role gate (TDD) (4 min)

Append:

```go
func TestAdminFeatures(t *testing.T) {
	// create an admin user directly (bootstrap only runs when users table is empty)
	admin := itUniqueUser(t)
	hash, _ := hashPassword("adminpass123")
	db.Pool.Exec(`INSERT INTO users (username,password_hash,display_name,role) VALUES ($1,$2,'IT Admin','admin')`, admin, hash)
	defer db.Pool.Exec(`DELETE FROM users WHERE username=$1`, admin)

	cAdmin := itLogin(t, admin, "adminpass123")
	resp, _ := cAdmin.Get(itBase + "/admin")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "IT Admin") {
		t.Fatalf("admin page status=%d (want 200)", resp.StatusCode)
	}

	// admin adds a user via the web form
	newU := itUniqueUser(t)
	form := url.Values{"username": {newU}, "password": {"userpass123"}, "role": {"user"}}
	r2, _ := cAdmin.PostForm(itBase+"/admin/users", form)
	r2.Body.Close()
	if r2.StatusCode != http.StatusFound || !strings.Contains(r2.Header.Get("Location"), "msg=user_ok") {
		t.Fatalf("add user redirect=%q (want msg=user_ok)", r2.Header.Get("Location"))
	}

	// non-admin is forbidden from /admin
	cPlain, plain := itNewUser(t, "IT Plain")
	r3, _ := cPlain.Get(itBase + "/admin")
	r3.Body.Close()
	if r3.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin status=%d (want 403)", r3.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM users WHERE username IN ($1,$2)`, newU, plain)
}
```

Run: `go test -run TestAdminFeatures ./... 2>&1 | tail -5` → PASS. Commit:
`git commit -am "test: admin features + role gate"`

---

### Task 12 — REST API Bearer auth (valid/invalid/expired) (TDD) (4 min)

Append:

```go
func TestAPIBearerAuth(t *testing.T) {
	_, u := itNewUser(t, "IT API") // client not needed; this test uses Bearer tokens only
	uid := itUserID(t, u)
	tok := itAPIToken(t, uid)

	// valid token -> /me 200 with the username
	req, _ := http.NewRequest("GET", itBase+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), u) {
		t.Fatalf("/me status=%d body=%s (want 200 + username)", resp.StatusCode, b)
	}

	// invalid token -> 401
	req2, _ := http.NewRequest("GET", itBase+"/api/v1/me", nil)
	req2.Header.Set("Authorization", "Bearer fsk_invalid")
	resp2, _ := http.DefaultClient.Do(req2)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid token status=%d (want 401)", resp2.StatusCode)
	}

	// expired token -> 401
	expRaw := "fsk_" + randomHex(32)
	db.Pool.Exec(`INSERT INTO api_tokens (user_id,name,token_hash,expires_at) VALUES ($1,'exp',$2, now() - interval '1 hour')`,
		uid, sha256sum(expRaw))
	req3, _ := http.NewRequest("GET", itBase+"/api/v1/me", nil)
	req3.Header.Set("Authorization", "Bearer "+expRaw)
	resp3, _ := http.DefaultClient.Do(req3)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired token status=%d (want 401)", resp3.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u) // cascades tokens
}
```

Run: `go test -run TestAPIBearerAuth ./... 2>&1 | tail -5` → PASS. Commit:
`git commit -am "test: REST API bearer auth valid/invalid/expired"`

---

### Task 13 — Worker-pool concurrency sanity (performance) (4 min)

Append a test that uploads several images at once and asserts they all finish within a bound,
exercising the goroutine pool. Keep it fast (reuse the two small images).

```go
func TestWorkerPoolConcurrency(t *testing.T) {
	c, u := itNewUser(t, "IT Perf")
	caseID := itCreateCase(t, c, "IT perf "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")
	single, _ := os.ReadFile("test_images/face_to_identify.webp")
	files := map[string][]byte{}
	for i := 0; i < 4; i++ { // 4 images: 2 multi (5 faces) + 2 single (1 face) = 12 faces
		if i%2 == 0 {
			files[fmt.Sprintf("m%d.webp", i)] = multi
		} else {
			files[fmt.Sprintf("s%d.webp", i)] = single
		}
	}
	zb := itBuildZip(t, files)
	start := time.Now()
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}
	faces := itWaitReady(t, caseID, 120*time.Second)
	elapsed := time.Since(start)
	if faces != 12 {
		t.Fatalf("concurrent extract got %d faces (want 12)", faces)
	}
	t.Logf("processed 4 images / 12 faces in %.1fs with %d workers", elapsed.Seconds(), cfg.Workers)
	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}
```

Run: `go test -run TestWorkerPoolConcurrency ./... 2>&1 | tail -6` → PASS (note the logged
elapsed time). Commit: `git commit -am "test: worker pool concurrency sanity"`

---

### Task 14 — Full suite + lint gate (final) (3 min)

Run everything and confirm clean:
```bash
gofmt -l .            # expected: no output (all formatted)
go vet ./...          # expected: no output
go test ./...         # expected: ok facesearch  (unit + integration, ~30-60s total)
```

Expected final `go test ./...` tail:
```
ok  	facesearch	~45s
```

If any single test is flaky on timing, raise its timeout (do NOT weaken assertions). Final
commit if anything changed:
```bash
git add -A && git commit -m "chore: integration suite green; gofmt/vet clean" || echo "clean"
```

## Tests / validation summary

| # | Test function | What it proves | Red expected? | Green after |
|---|---------------|----------------|---------------|-------------|
| 1-2 | (env) | Fixed Python on :8001; pgvector container reachable + schema | — | Task 1/2 |
| 3 | `TestBootSmoke` | Harness wired globals+router; /login renders | no | Task 3 |
| 4 | `TestRegisterLoginSession` | Register auto-login, bad password rejected, good login works | no (fix if red) | Task 4 |
| 5 | `TestCaseCreateAndList` | Case row owned by creator + listed on dashboard | no | Task 5 |
| 6 | `TestZipUploadExtractEmbed` | Go→Python→pgvector: 6 faces, dims set, bbox [x,y,w,h]>0, 512-d emb, files on disk (not base64) | only if Python stale | Task 6 |
| 7 | `TestMultiFileUpload` | Non-zip folder branch of ingestMultipart → 6 faces | no | Task 7 |
| 8 | `TestSearchByFaceAndProbe` | pgvector cosine: self-search top score ≥0.9; probe search creates run+hits | no | Task 8 |
| 9 | `TestShareCaseWithUser` | Shared (non-owned) case accessible to friend | YES (403) until fix | Task 9 fix in cases.go |
| 10 | `TestCaseDeleteCascades` | Delete removes case/images/faces rows + files on disk | no | Task 10 |
| 11 | `TestAdminFeatures` | Admin page, add user, non-admin 403 | no | Task 11 |
| 12 | `TestAPIBearerAuth` | Bearer valid→200 /me, invalid→401, expired→401 | no | Task 12 |
| 13 | `TestWorkerPoolConcurrency` | Goroutine pool processes 4 images/12 faces within bound | no | Task 13 |

TDD discipline: every task runs its test before committing; the only intentional red is Task 9
(sharing bug), which is fixed in the same task. Never weaken an assertion to pass — fix code or
raise a timing bound instead.

## Risks, tradeoffs, and open questions

1. **Integration tests need live Postgres + Python.** They self-skip (exit 0) when either is
   unreachable so `go test ./...` stays green elsewhere, but that means a silent skip can hide a
   broken environment. Mitigation: Task 1/2 verify both are up first; the final gate in Task 14
   should show real PASS lines, not "SKIP integration tests". If you see the SKIP line at Task
   14, stop and fix the env — do not accept it as green.
2. **Face counts are pinned to this machine's model + onnxruntime.** 5/1/6/12 come from buffalo_l
   on these exact images (insightface 2.1 + onnxruntime 1.31.1 CPU). A dependency upgrade could
   shift a borderline face by one. Mitigation: assertions are the spec — if they fail after an
   upgrade, re-measure ground truth with the Python probe and update constants deliberately.
3. **Shared dev DB has pre-existing rows** (2 users/2 cases/6 images). Tests create unique
   usernames and clean up their own rows/cases/files; they do not touch the pre-existing data.
   The 6 leftover images have no faces — if you start the real server, `RecoverStuckCases` will
   re-process them (harmless, each yields ~1 face). Do not assert global table counts in tests;
   always scope queries to your own case/user ids.
4. **Async processing makes tests timing-sensitive.** All waits use polling with generous bounds
   (90-120s) and a clear fatal on timeout. If CI is slow, raise the bound — never delete the
   assertion.
5. **`canAccessCase` fix changes behavior** for shared cases (they become accessible). That is the
   intended correction; existing `invalidateCaseAccess` already purges per-case cache entries on
   share/unshare, so no stale-cache regression is expected. The Task 9 test guards it.
6. **Out of scope by design:** CSRF/security hardening (explicitly deferred), Go-side bbox data
   migration (faces table is empty in this DB — nothing to migrate), frontend browser testing,
   CI pipeline setup. Python service internals are already covered by the previous phase's suite.
7. **Open question (not blocking):** should `docker-compose.yml` own a named volume that persists
   across `down`? Current file uses a named volume (`fs_pgdata`) so data survives; if you prefer
   ephemeral DBs for tests, switch to a bind mount or drop the volume — but keep it as-is unless
   asked.
