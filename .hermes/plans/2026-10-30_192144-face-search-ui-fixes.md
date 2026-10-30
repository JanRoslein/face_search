# FaceSearch UI fixes: query-image visibility, honest progress bar, upload validation, forensic file naming, unlock button

## Goal

Make the face-search workflow trustworthy end-to-end: show the query image on the search page, fix the progress bar that stalls at 0% by tracking per-image processing status (including failures), validate uploads (64 MB cap + magic-byte image check) and report rejected files, store uploaded images under their database UUID with the original filename preserved and always shown in the app (no hashing anywhere), surface a failed-images statistic, and gate face search behind an explicit unlock button.

## Current context / assumptions

### Codebase map (Go 1.27.3 + gin + pgx; Python FastAPI side service)

| File | Role |
|---|---|
| `main.go` | config (`cfg`), globals: `db`, `tmpl`, `i18n`, `workers`; startup applies `schema.sql` via `db.ApplySchema` (plain exec, idempotent DDL only — **no migration mechanism**, so new columns must be added as idempotent statements in `schema.sql`) |
| `routes.go` | router; `securityHeaders()` sets CSP (`img-src 'self' data:`); template funcs incl. `pct(done,total)` |
| `upload.go` | limits (`maxFileBytes = 15<<20`, `maxZipBytes = 150<<20`, `allowedImageExts`), `isAllowedImage`, `sanitizeFilename`, python client `callPython` (POST `/pipeline`, base64 image, returns `{width,height,faces:[{bbox,score,landmarks,embedding}]}`), worker pool (`processJob` → `processImage` per image → `finalizeCase`), `ingestMultipart` + `ingestZipPart` (web **and** API uploads both funnel here) |
| `cases.go` | `CaseRow`, `listAccessibleCases`, `CaseStatusJSON` (the endpoint the UI polls every 2 s), `CaseDetailPage`, `ServeImage` (`c.File` — Content-Type inferred from file extension, so stored files must keep their image extension) |
| `search.go` | `SearchPage` (renders `web/templates/search.html`), `FacesPickerHandler` (JSON for the face picker), `createSearchRun` (probe path stores probe as `randomHex(16)+ext` under `data/probes/`), `CreateSearchHandler`, `SearchResultsPage` (already shows the query image via `QueryURL`) |
| `api.go` | REST v1; `caseJSON()` includes `processed_count`; `APICaseGet` duplicates the case-row SQL |
| `download.go` | zip downloads already use the **original** `images.filename` inside zips + `manifest.json` |
| `schema.sql` | Postgres 16 + pgvector; `images(id, case_id, filename, stored_name, width, height, size_bytes, face_count, created_at)` — no status/hash columns yet |
| `web/templates/case_detail.html` | progress card (`#progress`, polled by JS), CTA card (only rendered when faces exist), upload form, image grid with bbox overlays + per-face chips |
| `web/templates/search.html` | case checkboxes, source radios (existing face / probe file), top-k; **no preview of the chosen query image** |
| `web/static/app.js` | vanilla JS: bbox drawing (`drawBoxes(img)` reads `data-bboxes` JSON attr + natural size), tag toggling, face picker, progress polling loop (2 s) on `/case/:id/status`, dashboard auto-refresh |
| `web/i18n/*.json` | 36 locales; **`TestI18nKeyParity` (i18n_test.go:44) requires every locale to have exactly the same keys as en.json** — new keys must be added to all 36 files. Established convention (see uncommitted diff): real translations in `en.json` + `cs.json`, English text copied into the other 34 locales |
| `integration_test.go` | full-stack tests against a **live Postgres + live Python service**; `TestMain` prints `SKIP integration tests (...)` and exits 0 if either is unreachable — always check that line is absent when you expect them to run. Helpers: `itNewUser`, `itCreateCase`, `itAPIToken`, `itBuildZip`, `itUploadZip`, `itWaitReady`, `itCSRF`. Test images: `test_images/faces_test.webp` (5 faces), `test_images/face_to_identify.webp` (1 face) |

### Environment facts (verified 2026-10-30 on this host)

- Go is **not** on PATH: use `export PATH=$PATH:/usr/local/go/bin`.
- Python service is already running at `http://127.0.0.1:8001` with models loaded (`/health` → `"models_loaded":true`). If it ever dies: `docker compose up -d python` (run the terminal command with background=true).
- Postgres is **not** running on localhost:5432. Start a throwaway one for tests — use `--network host`, **do not use `-p` port mapping** (this host's docker userland proxy resets TCP to mapped ports):
  ```bash
  docker rm -f fs-test-db 2>/dev/null
  docker run -d --name fs-test-db --network host \
    -e POSTGRES_USER=face_search -e POSTGRES_PASSWORD=secret -e POSTGRES_DB=face_search \
    pgvector/pgvector:pg16
  until docker exec fs-test-db pg_isready -U face_search -q; do sleep 1; done
  ```
  (`pgvector/pgvector:pg16` image is already pulled locally.)
- `go vet ./...` fails on this host with `open data/probes: permission denied` (root-owned dir) — use `go test .` and `gofmt -l *.go` instead.
- Working tree is **dirty**: 46 modified files (CSRF + security headers, search CTA card, favicon/logo, ~35 `hiw_*` i18n keys in all locales). Commit them first (Task 0) so each feature lands as a clean commit.
- Baseline verified: `go test -count=1 -run 'TestIsAllowedImage|TestParseTopK' .` → `ok facesearch`.

### Root cause of the "progress bar stuck at 0%" bug

The bar's numerator is `processed_count = count(images WHERE width IS NOT NULL)` (cases.go:58, cases.go:172-173, api.go:112). `width` is only written inside a transaction **after all face INSERTs succeed** (`upload.go:187`). Every failure path in `processImage` returns early and leaves `width NULL` forever:

1. stored file missing/unreadable on disk (e.g. volume ownership problems — this host has root-owned dirs under `data/`)
2. python pipeline error → additionally sets the **whole case** to `status='error'` (`upload.go:167`)
3. face INSERT failure or commit failure

Consequences: one bad image can freeze the bar at 0% (or partial) with the case stuck in `processing` forever, and there is no way to see *how many* images failed — which is exactly what the user also asked for as a statistic. The fix is per-image status tracking (`pending/done/failed` + reason); the bar then counts settled images (done+failed) so it always reaches 100%, and failures become visible data instead of silent stalls.

### Other current behaviors this plan changes (intentional)

- Per-file size limit: 15 MB → **64 MB** (`maxFileBytes`); zip caps raised to 512 MB compressed / 1 GB uncompressed.
- Files with a valid image extension but non-image content are now rejected at ingest via magic bytes (previously stored, then failed in the pipeline).
- Oversized/non-image files inside a **zip** no longer abort the whole upload; they're skipped and reported per file (direct uploads already skipped silently — now they're reported too).
- Stored filenames on disk: `randomHex(16)+ext` → `<image UUID>.<ext>` — the on-disk name becomes the row's primary key (`images.id`), so files join to DB rows and original filenames directly. **No hash is computed anywhere** (per user requirement); extracted faces are already keyed by their own UUID PK in `faces`.
- Case-level `status='error'` is no longer set for per-image pipeline failures; the case settles to `ready` with a failed count. (`error` remains in the schema and UI for catastrophic states.)

## Architecture / proposed approach

All changes stay inside the existing architecture: idempotent DDL appended to `schema.sql` (the app re-applies it at every startup), per-image status columns consumed by the same polling endpoint the UI already uses, one shared ingest path (`ingestMultipart`/`ingestZipPart`) hardened with buffering + magic-byte validation and UUID-based file naming, and pure template/JS additions for previews and the unlock gate. No new services, no new dependencies — `github.com/google/uuid` is already a project dependency (used by `randomUUID()` in search.go), and no hashing of any kind is introduced.

## Step-by-step tasks

Every task follows: write failing test → run it, confirm failure → implement minimally → run it, confirm pass → commit. Run all commands from the repo root with `export PATH=$PATH:/usr/local/go/bin` set once in your shell (terminal state persists). Integration tests need the throwaway DB + python service up per "Environment facts".

---

### Task 0 — Commit pending work (baseline)

```bash
git add -A && git status --short | head -20   # sanity: no data/ files staged (data/uploads is gitignored)
git commit -m "feat: CSRF + security headers, search CTA card, branding assets, how-it-works i18n"
```

Expected: one new commit; `git status --short` empty afterwards.

---

### Task 1 — Schema migration: per-image processing status (~3 min)

**Step 1.** Append to the **end** of `schema.sql`:

```sql
-- migration (idempotent, re-applied at every startup): per-image processing status
ALTER TABLE images ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE images ADD COLUMN IF NOT EXISTS fail_reason TEXT;
-- backfill: rows processed before this column existed have width set by the pipeline
UPDATE images SET status='done' WHERE width IS NOT NULL AND status='pending';
```

(No hash columns — storage is keyed by the existing UUID primary keys.)

**Step 2.** Verify it applies and is idempotent (TestMain runs `ApplySchema` on any non-skipped test run):

```bash
go test -count=1 -run TestBootSmoke .
docker exec fs-test-db psql -U face_search -d face_search \
  -c "SELECT column_name FROM information_schema.columns WHERE table_name='images' ORDER BY ordinal_position"
```

Expected: `ok facesearch` (and **no** `SKIP integration tests` line), then a column list ending with `status`, `fail_reason`. Run the same test a second time — still `ok` (idempotent).

**Step 3.** Commit: `git commit -am "schema: per-image processing status"`

---

### Task 2 — Progress fix backend: per-image status, settled/failed counts (~15 min)

**Step 1 (RED).** Add this test to `integration_test.go` (after `TestCaseProgressStatus`):

```go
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
```

Also patch the existing `TestCaseProgressStatus` (integration_test.go:765): add a field to its anonymous struct and one assertion after the unmarshal loop:

```go
		FailedCount    int    `json:"failed_count"`   // add next to ProcessedCount in the struct
...
	if d.ImageCount != 2 || d.ProcessedCount != 2 || d.FaceCount != 6 {
		t.Fatalf("progress data wrong: %+v (want images=2 processed=2 faces=6)", d)
	}
	if d.FailedCount != 0 {   // add after the line above
		t.Fatalf("unexpected failed_count=%d", d.FailedCount)
	}
```

Run and confirm failure:

```bash
go test -count=1 -run 'TestProgressWithFailedImages' .
```

Expected: FAIL — `case not ready despite per-image failure tracking` (old code sets the whole case to `error` when one image's pipeline call fails, and there is no `failed_count`).

**Step 2 (GREEN).** Implement. All edits below are in existing files; keep surrounding style (tabs).

`upload.go`:

a) No new imports needed in `upload.go` for this task (Task 4's storage helper reuses the existing `randomUUID()` from search.go).

b) Replace the failure paths of `processImage` so every exit marks the image, and success sets `status='done'`. New full function + helper:

```go
// markImageFailed records a per-image processing failure. The case itself is NOT
// marked 'error': it settles to 'ready' with a failed count (see finalizeCase).
func markImageFailed(imageID, reason string) {
	db.Pool.Exec(`UPDATE images SET status='failed', fail_reason=$2 WHERE id=$1`, imageID, reason)
}

// processImage runs the Python pipeline for one stored image and persists faces.
func (w *WorkerPool) processImage(caseID, imageID string) {
	var stored string
	if err := w.db.Pool.QueryRow(`SELECT stored_name FROM images WHERE id=$1`, imageID).Scan(&stored); err != nil {
		log.Printf("image %s: lookup failed: %v", imageID, err)
		markImageFailed(imageID, "db lookup failed")
		return
	}
	p := filepath.Join(cfg.DataDir, "uploads", caseID, stored)
	raw, err := os.ReadFile(p)
	if err != nil {
		log.Printf("read %s: %v", p, err)
		markImageFailed(imageID, "stored file missing or unreadable")
		return
	}
	out, err := w.callPython(raw)
	if err != nil {
		log.Printf("pipeline failed for image %s (case %s): %v", imageID, caseID, err)
		markImageFailed(imageID, "pipeline: "+err.Error())
		return
	}

	tx, err := w.db.Pool.Begin()
	if err != nil {
		log.Printf("tx: %v", err)
		markImageFailed(imageID, "db tx failed")
		return
	}
	defer tx.Rollback()
	for _, f := range out.Faces {
		lm, _ := json.Marshal(f.Landmarks)
		if _, err = tx.Exec(`INSERT INTO faces (image_id, bbox_x, bbox_y, bbox_w, bbox_h, det_score, landmarks, embedding)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8::vector)`,
			imageID, f.BBox[0], f.BBox[1], f.BBox[2], f.BBox[3], f.Score, lm, vecLiteral(f.Embedding)); err != nil {
			log.Printf("insert face: %v", err)
			markImageFailed(imageID, "db insert failed")
			return
		}
	}
	if _, err = tx.Exec(`UPDATE images SET width=$2, height=$3, face_count=$4, status='done' WHERE id=$1`,
		imageID, out.Width, out.Height, len(out.Faces)); err != nil {
		log.Printf("update image dims: %v", err)
		markImageFailed(imageID, "db update failed")
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("commit: %v", err)
		markImageFailed(imageID, "db commit failed")
		return
	}

	w.db.Pool.Exec(`UPDATE cases SET face_count=(SELECT count(*) FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1), updated_at=now() WHERE id=$1`, caseID)
}
```

c) `finalizeCase` — pending means "not settled yet":

```go
func (w *WorkerPool) finalizeCase(caseID string) {
	var pending int
	w.db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1 AND status NOT IN ('done','failed')`, caseID).Scan(&pending)
	if pending == 0 {
		w.db.Pool.Exec(`UPDATE cases SET status='ready', updated_at=now() WHERE id=$1 AND status<>'error'`, caseID)
	}
}
```

d) `settleCaseIfIdle` — same query change (`status NOT IN ('done','failed')` instead of `width IS NULL`).

e) `RecoverStuckCases` — re-queue only genuinely pending images: in its inner query replace `AND width IS NULL` with `AND status='pending'`.

`cases.go`:

f) Add to `CaseRow`: `FailedCount int` (after `ProcessedCount`).

g) In **all four** places that select the processed subquery — `listAccessibleCases`, `CaseStatusJSON`, `CaseDetailPage`, and in `api.go` `APICaseGet` — replace:

```sql
(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.width IS NOT NULL)
```

with two subqueries (settled, then failed):

```sql
(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status IN ('done','failed')),
(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='failed')
```

and add `&cr.FailedCount` to the corresponding `Scan(...)` calls (after `&cr.ProcessedCount`). In `APICaseGet` the target struct is `cs CaseRow` — same pattern.

h) `CaseStatusJSON`: add `"failed_count": cr.FailedCount` to the returned `gin.H`.

i) `api.go` `caseJSON()`: add `"failed_count": cs.FailedCount,` next to `"processed_count"`.

j) `cases.go` `ImageRow`: add fields and select them (needed by Task 3/5 templates):

```go
type ImageRow struct {
	ID         string
	Filename   string
	Width      sql.NullInt32
	Height     sql.NullInt32
	SizeBytes  int64
	FaceCount  int
	Status     string
	FailReason sql.NullString
	Faces      []FaceRow
	URL        string
}
```

In `CaseDetailPage` change the images query to:

```go
rows, err := db.Pool.Query(`SELECT id, filename, width, height, size_bytes, face_count, status, fail_reason FROM images WHERE case_id=$1 ORDER BY created_at`, caseID)
...
		rows.Scan(&im.ID, &im.Filename, &im.Width, &im.Height, &im.SizeBytes, &im.FaceCount, &im.Status, &im.FailReason)
```

k) `web/templates/docs.html` line ~32 (sample case JSON): after `"face_count": 31,` insert `"processed_count": 12, "failed_count": 0,`.

Run and confirm pass:

```bash
go test -count=1 -run 'TestProgressWithFailedImages|TestCaseProgressStatus' .
```

Expected: `ok facesearch` (no SKIP line). Also run the whole existing integration set that touches uploads to catch regressions early:

```bash
go test -count=1 -run 'TestZipUploadExtractEmbed|TestMultiFileUpload|TestWorkerPoolConcurrency|TestCaseDeleteCascades' .
```

Expected: `ok facesearch`.

**Step 3.** Commit: `git commit -am "fix: per-image processing status; progress counts settled images and reports failures"`

---

### Task 3 — Progress UI + failed-images statistic (~10 min)

**Step 1 (i18n).** Add these keys to **all 36** locale files. Real translations in `en.json` / `cs.json`; the other 34 locales get the English text (repo convention):

| key | en | cs |
|---|---|---|
| `progress_failed_count` | `{n} image(s) failed to process` | `Zpracování {n} obrázků selhalo` |
| `img_status_pending` | `Processing…` | `Zpracovávám…` |
| `img_failed` | `Failed to process` | `Zpracování selhalo` |

Insert them after the existing `"progress_processing"` line in each file (keeps diffs tidy). For the 34 non-en/cs locales, run this from the repo root **after** editing en.json and cs.json:

```bash
python3 - <<'EOF'
import json, glob, os
en = json.load(open('web/i18n/en.json'))
keys = ["progress_failed_count", "img_status_pending", "img_failed"]
for path in sorted(glob.glob('web/i18n/*.json')):
    lang = os.path.basename(path)[:-5]
    if lang in ('en', 'cs'):
        continue
    m = json.load(open(path))
    for k in keys:
        m[k] = en[k]
    json.dump(m, open(path, 'w'), ensure_ascii=False, indent=2)
print("done")
EOF
```

Verify parity (this is the guardrail — it must pass before any template work):

```bash
go test -count=1 -run 'TestI18n' .
```

Expected: `ok facesearch`.

**Step 2.** `web/templates/case_detail.html`:

a) Inside the progress card, after the `<div class="progress-track">…</div>` line (line ~28), add:

```html
  {{if .Case.FailedCount}}<div class="text-xs mt-2" style="color:rgb(var(--c-error))">{{.L.TArgs "progress_failed_count" "n" (printf "%d" .Case.FailedCount)}}</div>{{end}}
```

b) In the image grid figure, after the `{{if not $im.Faces}}…no_faces_found…{{end}}` line (line ~88), add per-image status chips:

```html
    {{if eq $im.Status "failed"}}<div class="px-3 pb-3 text-xs" style="color:rgb(var(--c-error))" title="{{$im.FailReason}}">⚠ {{$.L.T "img_failed"}} — {{$im.FailReason}}</div>
    {{else if eq $im.Status "pending"}}<div class="px-3 pb-3 muted text-xs">{{$.L.T "img_status_pending"}}</div>{{end}}
```

**Step 3.** `web/static/app.js` progress tick (lines ~228-235): replace the two lines that set bar width/text with:

```js
          if (pbar) pbar.style.width = pct + "%";
          if (ptxt) {
            var fail = d.failed_count || 0;
            ptxt.textContent = done + " / " + total + " (" + pct + "%)" + (fail ? " · " + fail + " failed" : "");
          }
```

**Step 4.** Verify: `go test -count=1 -run 'TestProgressWithFailedImages|TestCaseProgressStatus' .` → `ok facesearch`. (Template/JS changes are exercised end-to-end in Task 8's manual checklist; the Go tests guard the data they render.)

**Step 5.** Commit: `git commit -am "ui: progress bar shows settled count + failed-images statistic"`

---

### Task 4 — Upload validation: 64 MB cap, magic bytes, rejection reporting (~20 min)

**Step 1 (RED, unit).** Append to `upload_test.go`:

```go
func TestValidateImageMagic(t *testing.T) {
	jpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 20)...)
	png := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 4)...)
	webp := []byte("RIFF\x00\x00\x00\x00WEBP")
	bmp := append([]byte{'B', 'M'}, make([]byte, 8)...)
	okCases := []struct {
		ext  string
		head []byte
	}{
		{".jpg", jpg}, {".jpeg", jpg}, {".png", png}, {".webp", webp}, {".bmp", bmp},
	}
	for _, c := range okCases {
		if !validateImageMagic(c.ext, c.head) {
			t.Errorf("validateImageMagic(%q) = false, want true", c.ext)
		}
	}
	badHead := []byte("this is definitely not an image")
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp", ".bmp"} {
		if validateImageMagic(ext, badHead) {
			t.Errorf("validateImageMagic(%q, text bytes) = true, want false", ext)
		}
	}
	if validateImageMagic(".gif", []byte{0x47, 0x49, 0x46}) {
		t.Error("validateImageMagic(.gif) = true, want false")
	}
	if validateImageMagic(".jpg", nil) || validateImageMagic(".png", []byte{0x89}) {
		t.Error("short/empty heads must not match")
	}
}
```

Run: `go test -count=1 -run TestValidateImageMagic .` → FAIL (undefined function).

**Step 2 (GREEN, unit).** Add to `upload.go`:

```go
// validateImageMagic checks the leading bytes against the extension. The
// client-supplied Content-Type is untrusted; magic bytes are the source of truth.
func validateImageMagic(ext string, head []byte) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF
	case ".png":
		return len(head) >= 8 && bytes.Equal(head[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	case ".webp":
		return len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP"
	case ".bmp":
		return len(head) >= 2 && head[0] == 'B' && head[1] == 'M'
	}
	return false
}

type uploadReject struct {
	Name   string
	Reason string // i18n code suffix, resolved via .L.P("up_reason", reason)
}

// uploadFlash is a one-shot per-case report of the last upload (rejected files),
// rendered as a banner on the next case page load and cleared when consumed.
var uploadFlash = NewTTLCache(5 * time.Minute)
```

Run: `go test -count=1 -run TestValidateImageMagic .` → `ok facesearch`.

**Step 3 (RED, integration).** Append to `integration_test.go`:

```go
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
```

Run: `go test -count=1 -run TestUploadRejectsNonImageAndOversized .` → FAIL (`images in DB = 2` — old code accepts fake.jpg on extension alone).

**Step 4 (GREEN).** Rewrite the ingest paths in `upload.go`. Replace the constants block values:

```go
const (
	maxFilesPerUpload  = 200
	maxFileBytes       = 64 << 20                       // 64 MB per image
	maxZipBytes        = 512 << 20                      // compressed zip cap
	maxZipUncompressed = 1 << 30                        // total extracted cap (zip-bomb guard)
	allowedImageExts   = " .jpg .jpeg .png .webp .bmp " // space-padded both ends for the " ext " lookup
)
```

Replace `ingestMultipart`'s file loop body and tail with this version (signature unchanged; zip branch now also passes rejects):

```go
	var newImageIDs []string
	added := 0
	errKey := ""
	var rejects []uploadReject

	for _, fh := range c.Request.MultipartForm.File["files"] {
		if added >= maxFilesPerUpload || errKey != "" {
			break
		}
		name := sanitizeFilename(fh.Filename)

		switch strings.ToLower(filepath.Ext(name)) {
		case ".zip":
			rc, err := fh.Open()
			if err != nil {
				errKey = "io"
				continue
			}
			n, zerr := ingestZipPart(rc, dir, caseID, &newImageIDs, &rejects)
			rc.Close()
			if zerr != nil {
				log.Printf("zip ingest: %v", zerr)
				errKey = "zip"
				break
			}
			added += n
		default:
			ext := strings.ToLower(filepath.Ext(name))
			if !isAllowedImage(name) {
				rejects = append(rejects, uploadReject{name, "not_an_image"})
				continue
			}
			src, err := fh.Open()
			if err != nil {
				errKey = "io"
				break
			}
			raw, rerr := io.ReadAll(io.LimitReader(src, maxFileBytes+1))
			src.Close()
			if rerr != nil || int64(len(raw)) > maxFileBytes {
				rejects = append(rejects, uploadReject{name, "too_large"})
				continue
			}
			if !validateImageMagic(ext, raw) {
				rejects = append(rejects, uploadReject{name, "not_an_image"})
				continue
			}
			iid, werr := storeCaseImage(dir, caseID, name, ext, raw)
			if werr != nil {
				log.Printf("store image %s: %v", name, werr)
				errKey = "db"
				break
			}
			newImageIDs = append(newImageIDs, iid)
			added++
		}
	}

	if len(newImageIDs) > 0 {
		db.Pool.Exec(`UPDATE cases SET status='processing', image_count=image_count+$2, updated_at=now() WHERE id=$1`, caseID, len(newImageIDs))
		workers.Enqueue(caseID, newImageIDs)
	}
	settleCaseIfIdle(caseID)
	if len(rejects) > 0 {
		uploadFlash.Set("up:"+caseID, struct{ Accepted int; Rejects []uploadReject }{added, rejects})
	}
	return added, errKey
```

Replace `ingestZipPart` entirely (per-entry reject instead of aborting the whole zip):

```go
// ingestZipPart buffers the zip part (capped) and extracts allowed images with
// per-entry and total size caps to defend against zip bombs. Non-image or
// oversized entries are skipped and reported via rejects, not fatal.
func ingestZipPart(part io.Reader, dir, caseID string, newImageIDs *[]string, rejects *[]uploadReject) (int, error) {
	raw, err := io.ReadAll(io.LimitReader(part, maxZipBytes+1))
	if err != nil {
		return 0, err
	}
	if int64(len(raw)) > maxZipBytes {
		return 0, fmt.Errorf("zip exceeds %d bytes", maxZipBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return 0, fmt.Errorf("bad zip: %w", err)
	}
	added := 0
	var extracted int64
	for _, zf := range zr.File {
		name := sanitizeFilename(zf.Name)
		base := strings.ToLower(name)
		if zf.FileInfo().IsDir() || strings.HasPrefix(base, "__macosx") {
			continue
		}
		ext := filepath.Ext(base)
		if !isAllowedImage(base) {
			*rejects = append(*rejects, uploadReject{name, "not_an_image"})
			continue
		}
		if added >= maxFilesPerUpload {
			break
		}
		rc, err := zf.Open()
		if err != nil {
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(rc, maxFileBytes+1))
		rc.Close()
		if rerr != nil || int64(len(data)) > maxFileBytes {
			*rejects = append(*rejects, uploadReject{name, "too_large"})
			continue
		}
		if !validateImageMagic(ext, data) {
			*rejects = append(*rejects, uploadReject{name, "not_an_image"})
			continue
		}
		iid, werr := storeCaseImage(dir, caseID, name, ext, data)
		if werr != nil {
			return 0, werr
		}
		extracted += int64(len(data))
		if extracted > maxZipUncompressed {
			return 0, fmt.Errorf("zip uncompressed size exceeds limit (possible zip bomb)")
		}
		*newImageIDs = append(*newImageIDs, iid)
		added++
	}
	return added, nil
}

// storeCaseImage writes the bytes under the case dir named after a fresh UUID,
// which becomes the image's primary key (images.id == stored name without ext).
// The original upload filename is kept in images.filename for display/downloads.
func storeCaseImage(dir, caseID, name, ext string, raw []byte) (string, error) {
	id := randomUUID() // github.com/google/uuid via the search.go helper — no hashing involved
	stored := id + ext
	if err := os.WriteFile(filepath.Join(dir, stored), raw, 0o640); err != nil {
		return "", err
	}
	err := db.Pool.QueryRow(`INSERT INTO images (id, case_id, filename, stored_name, size_bytes) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		id, caseID, name, stored, int64(len(raw))).Scan(&id)
	return id, err
}
```

Note: `storeCaseImage` lands here (not in Task 5) because the buffered-bytes refactor makes UUID naming a natural part of the same rewrite; Task 5 only adds its test + UI. If you prefer strict task separation, move it — but don't duplicate the write+insert logic twice.

**Step 5.** Rejection banner. In `cases.go` `CaseDetailPage`, before `renderPage`:

```go
	var upRejected struct{ Accepted int; Rejects []uploadReject }
	if v, ok := uploadFlash.Get("up:" + caseID); ok {
		uploadFlash.Delete("up:" + caseID)
		upRejected = v.(struct{ Accepted int; Rejects []uploadReject })
	}
```

and add `"UpRejected": upRejected,` to the `gin.H`. In `web/templates/case_detail.html`, after the existing `{{if .UpErr}}…{{end}}` line (line ~18):

```html
{{if .UpRejected.Rejects}}<div class="banner-error"><strong>{{.L.TArgs "up_rejected_title" "n" (printf "%d" (len .UpRejected.Rejects))}}</strong>
  {{range $r := .UpRejected.Rejects}} <span title="{{$r.Name}}">{{$r.Name}}</span> ({{$.L.P "up_reason" $r.Reason}}){{end}}</div>{{end}}
```

**Step 6.** i18n keys `up_rejected_title` / `up_reason_not_an_image` / `up_reason_too_large`:

| key | en | cs |
|---|---|---|
| `up_rejected_title` | `{n} file(s) were not imported:` | `{n} soubor(ů) nebylo importováno:` |
| `up_reason_not_an_image` | `not an image (bad magic bytes)` | `není obrázek (neplatné hlavičkové bajty)` |
| `up_reason_too_large` | `exceeds 64 MB limit` | `překračuje limit 64 MB` |

Same procedure as Task 3 step 1: edit en.json + cs.json, then re-run the bulk python script with these three keys added to its `keys` list (extend the existing script's list; it overwrites non-en/cs values from en). Verify: `go test -count=1 -run 'TestI18n' .` → ok.

**Step 7.** Run and confirm pass:

```bash
go test -count=1 -run 'TestValidateImageMagic|TestUploadRejectsNonImageAndOversized' .
go test -count=1 -run 'TestZipUploadExtractEmbed|TestMultiFileUpload' .   # regression guard
```

Expected: both `ok facesearch`.

**Step 8.** Commit: `git commit -am "feat: upload validation (64 MB cap, magic bytes) with per-file rejection reporting"`

---

### Task 5 — UUID file naming + original filename visibility in UI (~10 min)

`storeCaseImage` already writes `<uuid>.<ext>` named after the image's primary key (Task 4). This task proves the naming and makes sure the app always shows the **original filename** — never a key or hash.

**Step 1 (RED).** Append to `integration_test.go`:

```go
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
```

Run → FAIL on the `download=` assertion (the current template has a bare `download` attribute, so browsers save under the stored name; naming and filename display already hold after Tasks 3/4).

**Step 2 (GREEN).** In `web/templates/case_detail.html` replace the figcaption block (lines ~84-87):

```html
    <figcaption class="p-3 flex items-center justify-between gap-2 text-sm">
      <span class="muted truncate" title="{{$im.Filename}}">{{$im.Filename}}</span>
      <a href="{{$im.URL}}" download="{{$im.Filename}}" class="btn btn-outlined btn-sm shrink-0">{{.L.T "open"}}</a>
    </figcaption>
```

(`download=` makes the browser save under the original filename. On disk / in the DB the file is keyed by its UUID — `images.id` equals the stored name without extension, and faces are keyed by their own UUID PK — but the app never displays those keys, only filenames.)

Run → `ok facesearch`.

**Step 3.** Commit: `git commit -am "feat: UUID-named storage files; original filename shown and used for downloads"`

---

### Task 6 — Search page: query image must be visible (~10 min)

The results page already shows the compared face; this adds it to `/search` itself, before running.

**Step 1 (RED).** Append to `integration_test.go`:

```go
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
```

Run → FAIL.

**Step 2 (GREEN).** `web/templates/search.html`:

a) Probe box — add the input id and a preview container:

```html
    <div id="probe-box">
      <label class="btn btn-outlined cursor-pointer inline-flex">
        {{.L.T "probe_image"}}
        <input type="file" name="probe" id="probe-file" accept=".jpg,.jpeg,.png,.webp,.bmp" class="hidden">
      </label>
      <!-- live preview of the selected probe (client-side, before submit) -->
      <div id="probe-preview" style="display:none" class="mt-3 flex items-center gap-2 flex-wrap">
        <img id="probe-preview-img" src="" alt="" style="max-height:20rem" class="rounded-eds">
        <span id="probe-preview-name" class="muted text-xs"></span>
      </div>
    </div>
```

b) Inside `#existing-box`, after the `<div id="picker-faces" …></div>` line, add:

```html
      <!-- preview of the face that will be used as the query -->
      <div id="picked-face-box" style="display:none" class="mt-3">
        <p class="text-sm font-medium mb-1">{{.L.T "selected_query_face"}}</p>
        <div class="relative inline-block max-w-[160px]"><img id="picked-face-img" src="" alt="" class="w-full rounded-eds"></div>
      </div>
```

(Only use classes already present in `web/static/css/tailwind.css` — it's a JIT build; anything else goes inline as shown.)

**Step 3.** `web/static/app.js`:

a) Inside the existing picker block, extend the click handler — after `pickedFace.value = f.id;` add:

```js
            var pbox = document.getElementById("picked-face-box");
            var pimg = document.getElementById("picked-face-img");
            if (pbox && pimg) {
              pimg.src = "/img/" + encodeURIComponent(f.img);
              pimg.setAttribute("data-bboxes", JSON.stringify([[f.bx, f.by, f.bw, f.bh]]));
              pbox.style.display = "";
              requestAnimationFrame(function () { drawBoxes(pimg); });
            }
```

b) New section after the picker block:

```js
  /* ---------- search page: live preview of the selected probe file ---------- */
  var probeFile = document.getElementById("probe-file");
  if (probeFile) {
    var probePrev = document.getElementById("probe-preview");
    var prevImg = document.getElementById("probe-preview-img");
    var prevName = document.getElementById("probe-preview-name");
    var prevURL = null;
    probeFile.addEventListener("change", function () {
      if (prevURL) URL.revokeObjectURL(prevURL);
      var f = probeFile.files && probeFile.files[0];
      if (!f || !probePrev) return;
      prevURL = URL.createObjectURL(f);
      prevImg.src = prevURL;
      prevName.textContent = f.name + " (" + (f.size / 1048576).toFixed(1) + " MB)";
      probePrev.style.display = "flex";
    });
  }
```

**Step 4.** CSP: object URLs are `blob:` — the current policy (`img-src 'self' data:` in `routes.go` `securityHeaders`) would block the preview. Change that one string to:

```go
csp := "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
```

**Step 5.** i18n key `selected_query_face` (en: `Selected query face`, cs: `Vybraný obličej dotazu`) — same all-locales procedure as Task 3 step 1. Verify `go test -count=1 -run 'TestI18n' .` → ok.

**Step 6.** Run → `go test -count=1 -run TestSearchPageShowsQueryPreviews .` → `ok facesearch`. Commit: `git commit -am "feat: show query image on search page (probe preview + selected face)"`

---

### Task 7 — Unlock button gating face search (~8 min)

**Step 1 (RED).** Append to `integration_test.go`:

```go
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
```

Run → FAIL (no `data-search-gate` attribute).

**Step 2 (GREEN).** In `web/templates/case_detail.html` replace the existing CTA card block (lines ~31-37, `<!-- post-upload CTA … -->` through its closing `{{end}}`) with:

```html
<!-- search gate: locked until processing finished AND faces exist; app.js reloads on ready so it unlocks live -->
<div class="card-filled card-pad mb-6 flex items-center justify-between gap-4" data-search-gate="{{if and .Case.FaceCount (ne .Case.Status "processing")}}unlocked{{else}}locked{{end}}">
  <span class="font-medium">{{.L.T "search_cta_title"}}</span>
  {{if and .Case.FaceCount (ne .Case.Status "processing")}}
  <a href="/search?case_id={{.Case.ID}}" class="btn btn-filled shrink-0">🔓 {{.L.T "search_unlock_btn"}} →</a>
  {{else if eq .Case.Status "processing"}}
  <span class="btn btn-outlined shrink-0" style="opacity:.45;pointer-events:none" aria-disabled="true">🔒 {{.L.T "status_processing"}}</span>
  {{else}}
  <span class="btn btn-outlined shrink-0" style="opacity:.45;pointer-events:none" aria-disabled="true">🔒 {{.L.T "search_locked_nofaces"}}</span>
  {{end}}
</div>
```

**Step 3.** i18n keys `search_unlock_btn` (en: `Unlock face search`, cs: `Odemknout vyhledávání obličejů`) and `search_locked_nofaces` (en: `No faces found in this case yet`, cs: `V tomto případě zatím nebyly nalezeny žádné obličeje`) — all-locales procedure. Verify i18n tests → ok.

**Step 4.** Run → `go test -count=1 -run TestCaseUnlockButton .` → `ok facesearch`. Commit: `git commit -am "feat: unlock button gates face search until embeddings are ready"`

---

### Task 8 — Full verification (~20 min)

```bash
gofmt -l *.go                      # expected: no output
go test -count=1 .                 # FULL suite incl. all integration tests; expect "ok facesearch" and NO "SKIP integration tests" line (takes a few minutes on CPU inference)
```

Docker smoke (proves the Dockerfile builds and the schema migration applies to a fresh volume):

```bash
docker compose build api && docker compose up -d api     # run with background=true in the terminal tool
sleep 5; curl -s http://localhost:8080/login | head -c 120    # expect HTML starting with <!doctype html> or <html
docker logs facesearch-api 2>&1 | tail -5                    # expect "worker pool started" and no fatal errors
```

Manual browser checklist (http://localhost:8080, log in as admin `100000`/`secret`):

1. Create a case; upload a folder containing one real photo **and** a text file renamed to `.jpg`. Expect: rejection banner naming the fake file with "not an image (bad magic bytes)"; progress bar moves and reaches 100%; no failed count if all real images processed.
2. Upload a truncated/corrupt JPEG (valid `FF D8 FF` header, garbage body). Expect: case settles to Ready, red line "N image(s) failed to process", the figure shows ⚠ Failed to process with the reason; bar reached 100%.
3. Search page: pick a probe file → preview appears with filename + size; switch to existing face, pick one → "Selected query face" box shows that face with its bbox. Run the search — results page still shows the compared face as before.
4. Case page while processing: gate card locked (🔒 Processing faces…); after ready it flips to 🔓 Unlock face search; clicking lands on /search with the case preselected and checked.
5. Image grid: original filenames visible (no UUIDs or other keys shown anywhere); "Open" download saves under the original name; on disk, files are named `<image-uuid>.<ext>` matching `images.id`.

Final state check:

```bash
git log --oneline -10   # expect Task 0 commit + one commit per task (Tasks 1-7) on top of 007347e
```

## Tests / validation summary

| Test | Type | Guards |
|---|---|---|
| `TestValidateImageMagic` | unit, no deps | magic-byte validator incl. short/empty heads |
| `TestProgressWithFailedImages` | integration | case settles to ready with 1 failed image; status JSON carries settled + failed counts; fail_reason persisted |
| `TestCaseProgressStatus` (patched) | integration | regression: healthy run has `failed_count=0`, processed=2 |
| `TestUploadRejectsNonImageAndOversized` | integration | bad-magic and >64 MB files rejected, only valid file stored, banner lists both rejects |
| `TestStoredFileNamingAndFilenameVisibility` | integration | stored_name == images.id + ext (file on disk), UI shows the original filename and downloads under it — no keys/hashes shown |
| `TestSearchPageShowsQueryPreviews` | integration | /search renders probe preview + picked-face containers |
| `TestCaseUnlockButton` | integration | gate locked on fresh case, unlocked with link after ready+faces |
| `TestI18n*` (existing) | unit | key parity across all 36 locales, placeholders preserved, no empty translations |
| Existing upload/search/delete/concurrency tests | integration | regression guard for the rewritten ingest + worker paths |

TDD discipline per task: RED run output is specified in each step; do not implement a step's code before its test fails.

## Risks, tradeoffs, and open questions

- **Memory**: direct uploads now buffer up to 64 MB per file and zips up to 512 MB in RAM (the zip path already buffered the whole archive pre-change). Fine for a police-workstation deployment with few concurrent users; if this ever becomes multi-user public-facing, stream-hash instead of buffering.
- **CSP `blob:`** added to `img-src` so object-URL previews work. Blobs are only created by our own JS from user-selected files — low risk, but it is a policy relaxation (noted here deliberately).
- **Legacy rows**: images processed before this change get `status='done'` via the backfill and keep their old random-hex stored names (the `stored_name` column is the source of truth, so nothing breaks); new uploads get UUID names. Truly stuck legacy rows (`width IS NULL`) stay `pending` and are retried once on next restart, then marked failed.
- **Case-level `error` status** is no longer produced by per-image failures (only pre-existing catastrophic paths). The UI still renders it if present. If you'd rather keep a case in `error` when *all* images fail, that's a one-line change in `finalizeCase` — not done (YAGNI; the failed count + chips already surface it).
- **Zip noise**: non-image files inside zips (e.g. `.DS_Store`, READMEs) now appear in the rejection banner instead of vanishing silently. Intentional, but slightly noisier for casual users.
- **Flash banner is in-memory** (`uploadFlash`): a server restart between upload and page load loses it. Acceptable for one-shot feedback; the DB-tracked processing failures are not affected.
- **Open question — probes**: probe images (search queries) still use `randomHex(16)+ext` naming under `data/probes/`. Left as-is because they're ephemeral query photos, not evidence. Say the word if you want UUID naming for consistency.
- **Open question — dashboard stats**: failed count is shown on the case page (where the progress bar lives). A global "failed images" card on the dashboard was skipped as YAGNI; trivial to add later via `userFaceStats`.
