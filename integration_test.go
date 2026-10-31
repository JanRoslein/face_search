package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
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
	dsn := envOr("FS_TEST_DSN", "postgres://face_search:secret@localhost:5432/face_search?sslmode=disable")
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
	// CheckRedirect: capture the original 302 instead of following to the dashboard.
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
	// CheckRedirect: capture the original 302 instead of following to the dashboard.
	c := &http.Client{Jar: jar, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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

// itCSRF fetches an authenticated page and extracts the CSRF token from <meta name="csrf">.
func itCSRF(t *testing.T, c *http.Client) string {
	t.Helper()
	resp, err := c.Get(itBase + "/")
	if err != nil {
		t.Fatalf("csrf fetch: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	m := regexp.MustCompile(`<meta name="csrf" content="([0-9a-f]+)">`).FindSubmatch(b)
	if m == nil {
		t.Fatalf("csrf meta not found (status=%d)", resp.StatusCode)
	}
	return string(m[1])
}

// itCreateCase posts to the web endpoint and returns the new case id from the redirect.
func itCreateCase(t *testing.T, c *http.Client, title string) string {
	t.Helper()
	form := url.Values{"title": {title}, "description": {"it"}, "csrf": {itCSRF(t, c)}}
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
	cBad := &http.Client{Jar: jarBad, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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

func TestZipUploadExtractEmbed(t *testing.T) {
	c, u := itNewUser(t, "IT E2E")
	caseID := itCreateCase(t, c, "IT e2e "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, err := os.ReadFile("test_images/faces_test.webp") // 5 faces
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
	json.NewDecoder(resp.Body).Decode(&created)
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
	var created2 struct {
		RunID string `json:"run_id"`
	}
	json.NewDecoder(resp2.Body).Decode(&created2)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated || created2.RunID == "" {
		t.Fatalf("probe search status=%d", resp2.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestShareCaseWithUser(t *testing.T) {
	cOwner, owner := itNewUser(t, "IT Owner")
	caseID := itCreateCase(t, cOwner, "IT shared "+owner)

	// friend is created + logged in via the helper (already authenticated client returned)
	cFriend, friend := itNewUser(t, "IT Friend")

	// owner shares the case with friend via web endpoint
	form := url.Values{"username": {friend}, "csrf": {itCSRF(t, cOwner)}}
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
	form := url.Values{"username": {newU}, "password": {"userpass123"}, "role": {"user"}, "csrf": {itCSRF(t, cAdmin)}}
	r2, _ := cAdmin.PostForm(itBase+"/admin/users", form)
	io.Copy(io.Discard, r2.Body)
	r2.Body.Close()
	if r2.StatusCode != http.StatusFound || !strings.Contains(r2.Header.Get("Location"), "msg=user_ok") {
		t.Fatalf("add user redirect=%q (want msg=user_ok)", r2.Header.Get("Location"))
	}

	// non-admin is forbidden from /admin
	cPlain, plain := itNewUser(t, "IT Plain")
	r3, _ := cPlain.Get(itBase + "/admin")
	io.Copy(io.Discard, r3.Body)
	r3.Body.Close()
	if r3.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin status=%d (want 403)", r3.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM users WHERE username IN ($1,$2)`, newU, plain)
}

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
	io.Copy(io.Discard, resp2.Body)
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
	io.Copy(io.Discard, resp3.Body)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired token status=%d (want 401)", resp3.StatusCode)
	}

	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u) // cascades tokens
}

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

func TestCaseProgressStatus(t *testing.T) {
	c, u := itNewUser(t, "IT Prog")
	caseID := itCreateCase(t, c, "IT progress "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")
	single, _ := os.ReadFile("test_images/face_to_identify.webp")
	zb := itBuildZip(t, map[string][]byte{"a.webp": multi, "b.webp": single})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}

	// poll the session-auth JSON status endpoint until ready (this is what the UI polls)
	var d struct {
		Status         string `json:"status"`
		ImageCount     int    `json:"image_count"`
		ProcessedCount int    `json:"processed_count"`
		FailedCount    int    `json:"failed_count"`
		FaceCount      int    `json:"face_count"`
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := c.Get(itBase + "/case/" + caseID + "/status")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status endpoint=%d body=%s", resp.StatusCode, b)
		}
		json.Unmarshal(b, &d)
		if d.Status == "ready" || d.Status == "error" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if d.Status != "ready" {
		t.Fatalf("case not ready: %+v", d)
	}
	if d.ImageCount != 2 || d.ProcessedCount != 2 || d.FaceCount != 6 {
		t.Fatalf("progress data wrong: %+v (want images=2 processed=2 faces=6)", d)
	}
	if d.FailedCount != 0 {
		t.Fatalf("unexpected failed_count=%d", d.FailedCount)
	}

	// the API case JSON must carry processed_count too (REST consumers poll this one)
	req, _ := http.NewRequest("GET", itBase+"/api/v1/cases/"+caseID, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	var apiCase map[string]any
	json.Unmarshal(b2, &apiCase)
	if pc, ok := apiCase["processed_count"].(float64); !ok || int(pc) != 2 {
		t.Fatalf("API case JSON missing processed_count=2: %v", apiCase["processed_count"])
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestProgressWithFailedImages(t *testing.T) {
	c, u := itNewUser(t, "IT FailProg")
	caseID := itCreateCase(t, c, "IT failprog "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, err := os.ReadFile("test_images/faces_test.webp") // 5 faces, valid
	if err != nil {
		t.Fatal(err)
	}
	// passes the JPEG magic check (FF D8 FF) but is undecodable -> pipeline HTTP 400
	corruptJpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte("B"), 512)...)

	zb := itBuildZip(t, map[string][]byte{"good.webp": multi, "corrupt.jpg": corruptJpg})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}

	var d struct {
		Status         string `json:"status"`
		ImageCount     int    `json:"image_count"`
		ProcessedCount int    `json:"processed_count"`
		FailedCount    int    `json:"failed_count"`
		FaceCount      int    `json:"face_count"`
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := c.Get(itBase + "/case/" + caseID + "/status")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		json.Unmarshal(b, &d)
		if d.Status == "ready" || d.Status == "error" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if d.Status != "ready" {
		t.Fatalf("case not ready despite per-image failure tracking: %+v", d)
	}
	if d.ImageCount != 2 || d.ProcessedCount != 2 || d.FailedCount != 1 || d.FaceCount != 5 {
		t.Fatalf("progress data wrong: %+v (want images=2 settled=2 failed=1 faces=5)", d)
	}

	var status, reason string
	db.Pool.QueryRow(`SELECT status, COALESCE(fail_reason,'') FROM images WHERE case_id=$1 AND filename='corrupt.jpg'`, caseID).Scan(&status, &reason)
	if status != "failed" || !strings.Contains(reason, "decode") {
		t.Fatalf("corrupt image row: status=%q reason=%q (want failed + decode error)", status, reason)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestUploadRejectsNonImageAndOversized(t *testing.T) {
	c, u := itNewUser(t, "IT Reject")
	caseID := itCreateCase(t, c, "IT reject "+u)
	tok := itAPIToken(t, itUserID(t, u))

	valid, err := os.ReadFile("test_images/face_to_identify.webp")
	if err != nil {
		t.Fatal(err)
	}
	oversized := make([]byte, maxFileBytes+1) // 64 MB + 1 byte
	for i := range oversized {
		oversized[i] = 'x'
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	add := func(name string, data []byte) { fw, _ := mw.CreateFormFile("files", name); fw.Write(data) }
	add("valid.webp", valid)
	add("fake.jpg", []byte("not a jpeg at all")) // bad magic bytes
	add("toolarge.png", oversized)               // over the 64 MB cap
	mw.Close()

	req, _ := http.NewRequest("POST", itBase+"/api/v1/cases/"+caseID+"/images", &body)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status=%d (want 202)", resp.StatusCode)
	}

	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1`, caseID).Scan(&n)
	if n != 1 {
		t.Fatalf("images in DB = %d (want exactly the 1 valid file)", n)
	}

	page, _ := c.Get(itBase + "/case/" + caseID)
	b, _ := io.ReadAll(page.Body)
	page.Body.Close()
	bodyStr := string(b)
	if !strings.Contains(bodyStr, "fake.jpg") || !strings.Contains(bodyStr, "toolarge.png") {
		t.Fatalf("rejection banner missing rejected filenames (body head: %.500s)", bodyStr)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestStoredFileNamingAndFilenameVisibility(t *testing.T) {
	c, u := itNewUser(t, "IT Name")
	caseID := itCreateCase(t, c, "IT name "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, err := os.ReadFile("test_images/faces_test.webp")
	if err != nil {
		t.Fatal(err)
	}
	zb := itBuildZip(t, map[string][]byte{"faces_test.webp": multi})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}

	var imgID, stored string
	db.Pool.QueryRow(`SELECT id, stored_name FROM images WHERE case_id=$1`, caseID).Scan(&imgID, &stored)
	if want := imgID + ".webp"; stored != want {
		t.Fatalf("stored_name=%q (want the image UUID + ext: %q)", stored, want)
	}
	if _, err := os.Stat(cfg.DataDir + "/uploads/" + caseID + "/" + stored); err != nil {
		t.Fatalf("stored file missing on disk: %v", err)
	}

	page, _ := c.Get(itBase + "/case/" + caseID)
	b, _ := io.ReadAll(page.Body)
	page.Body.Close()
	bodyStr := string(b)
	if !strings.Contains(bodyStr, "faces_test.webp") {
		t.Fatalf("case page missing original filename (body head: %.500s)", bodyStr)
	}
	if !strings.Contains(bodyStr, `download="faces_test.webp"`) {
		t.Fatalf("open/download link must save under the original filename")
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestSearchPageShowsQueryPreviews(t *testing.T) {
	c, u := itNewUser(t, "IT Prev")
	resp, err := c.Get(itBase + "/search")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	bodyStr := string(b)
	for _, want := range []string{`id="probe-preview"`, `id="picked-face-box"`, `id="probe-file"`} {
		if !strings.Contains(bodyStr, want) {
			t.Fatalf("/search missing %s", want)
		}
	}
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestCaseUnlockButton(t *testing.T) {
	c, u := itNewUser(t, "IT Unlock")
	caseID := itCreateCase(t, c, "IT unlock "+u)
	tok := itAPIToken(t, itUserID(t, u))

	// locked: fresh case has no faces yet
	page, _ := c.Get(itBase + "/case/" + caseID)
	b, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if !strings.Contains(string(b), `data-search-gate="locked"`) {
		t.Fatalf("fresh case should show locked search gate")
	}

	multi, _ := os.ReadFile("test_images/faces_test.webp") // 5 faces
	zb := itBuildZip(t, map[string][]byte{"faces_test.webp": multi})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}
	itWaitReady(t, caseID, 90*time.Second)

	page2, _ := c.Get(itBase + "/case/" + caseID)
	b2, _ := io.ReadAll(page2.Body)
	page2.Body.Close()
	s2 := string(b2)
	if !strings.Contains(s2, `data-search-gate="unlocked"`) || !strings.Contains(s2, `/search?case_id=`+caseID) {
		t.Fatalf("ready case with faces should show unlocked gate linking to /search (body head: %.500s)", s2)
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestMyStats(t *testing.T) {
	c, u := itNewUser(t, "IT Stats")
	caseID := itCreateCase(t, c, "IT stats "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")        // 5 faces
	single, _ := os.ReadFile("test_images/face_to_identify.webp") // 1 face
	zb := itBuildZip(t, map[string][]byte{"a.webp": multi, "b.webp": single})
	if sc := itUploadZip(t, tok, caseID, zb); sc != http.StatusAccepted {
		t.Fatalf("upload %d", sc)
	}
	itWaitReady(t, caseID, 90*time.Second)

	req, _ := http.NewRequest("GET", itBase+"/api/v1/my-stats", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var st struct {
		Cases           int   `json:"cases"`
		Images          int64 `json:"images"`
		ImagesWithFaces int64 `json:"images_with_faces"`
		Faces           int64 `json:"faces"`
	}
	json.Unmarshal(b, &st)
	if resp.StatusCode != 200 || st.Cases < 1 || st.Images != 2 || st.ImagesWithFaces != 2 || st.Faces != 6 {
		t.Fatalf("my-stats=%+v status=%d (want cases>=1 images=2 with_faces=2 faces=6)", st, resp.StatusCode)
	}

	// dashboard HTML must show the same numbers in stat cards
	resp2, _ := c.Get(itBase + "/")
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(string(b2), "stat-images-with-faces") || !strings.Contains(string(b2), ">6<") {
		t.Fatalf("dashboard missing stat cards (images_with_faces / faces=6)")
	}

	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	os.RemoveAll(cfg.DataDir + "/uploads/" + caseID)
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestHowItWorksPage(t *testing.T) {
	c, u := itNewUser(t, "IT How")
	resp, err := c.Get(itBase + "/how-it-works")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(b)
	for _, want := range []string{"final decision", "forensic", "body fat"} {
		if !strings.Contains(strings.ToLower(body), want) {
			t.Fatalf("/how-it-works missing %q content", want)
		}
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestPasswordChangeInvalidatesSessions(t *testing.T) {
	cA, u := itNewUser(t, "IT PassChg") // session A (password: password123)
	cB := itLogin(t, u, "password123")   // second live session B

	// change the password using session A
	form := url.Values{"current_password": {"password123"}, "new_password": {"newpass456"},
		"confirm_password": {"newpass456"}, "csrf": {itCSRF(t, cA)}}
	resp, err := cA.PostForm(itBase+"/profile/password", form)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("password change status=%d (want 302)", resp.StatusCode)
	}

	// session B must be dead: GET / redirects to /login
	r2, err := cB.Get(itBase + "/")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r2.Body)
	r2.Body.Close()
	if r2.StatusCode == 200 {
		t.Fatalf("old session still valid after password change (status %d)", r2.StatusCode)
	}

	// new credentials work
	cC := itLogin(t, u, "newpass456")
	r3, err := cC.Get(itBase + "/")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, r3.Body)
	r3.Body.Close()
	if r3.StatusCode != 200 {
		t.Fatalf("login with new password failed: %d", r3.StatusCode)
	}
	db.Pool.Exec(`DELETE FROM users WHERE username=$1`, u)
}

func TestLastAdminProtected(t *testing.T) {
	// one and only admin, created directly in the DB (same pattern as TestAdminFeatures)
	admin := itUniqueUser(t)
	hash, _ := hashPassword("adminpass123")
	db.Pool.Exec(`INSERT INTO users (username,password_hash,display_name,role) VALUES ($1,$2,'IT Admin','admin')`, admin, hash)
	defer db.Pool.Exec(`DELETE FROM users WHERE username=$1`, admin)
	cA := itLogin(t, admin, "adminpass123")

	// demoting the last admin must be refused
	form := url.Values{"user_id": {fmt.Sprint(itUserID(t, admin))}, "role": {"user"}, "csrf": {itCSRF(t, cA)}}
	resp, err := cA.PostForm(itBase+"/admin/users/role", form)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" || !strings.Contains(loc, "err=last_admin") {
		t.Fatalf("demoting the last admin was not refused (location %q)", loc)
	}

	// with a second admin present, demotion succeeds
	other := itUniqueUser(t)
	defer db.Pool.Exec(`DELETE FROM users WHERE username=$1`, other)
	form2 := url.Values{"username": {other}, "password": {"otherpass123"}, "display_name": {"Second"}, "role": {"admin"}, "csrf": {itCSRF(t, cA)}}
	resp2, err := cA.PostForm(itBase+"/admin/users", form2)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp2.Body)
	resp2.Body.Close()
	if !strings.Contains(resp2.Header.Get("Location"), "msg=user_ok") {
		t.Fatalf("adding second admin failed (location %q)", resp2.Header.Get("Location"))
	}

	form3 := url.Values{"user_id": {fmt.Sprint(itUserID(t, admin))}, "role": {"user"}, "csrf": {itCSRF(t, cA)}}
	resp3, err := cA.PostForm(itBase+"/admin/users/role", form3)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp3.Body)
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
