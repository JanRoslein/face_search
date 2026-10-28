# Plan: FaceSearch app + REST API feature completion & eUprava Tailwind frontend

Date: 2026-10-28 · Workspace: /home/parrot/Documents/face_search

## Goal

Close the remaining backend gaps (real progress data, user-level stats, "how it works"
page) and rebuild the entire web UI on offline Tailwind following the eUprava design system
with a light/dark switch — without breaking any existing working feature.

## Current context / assumptions

Verified facts (trust these; do not re-derive):

**Most of the requested features ALREADY EXIST.** Do not rebuild them, restyle only:
- Register without admin approval → `RegisterHandler` (`auth.go:305`) creates the user and
  auto-login session directly. Sign-in via `/login`.
- Case create/delete with full cascade (images + embeddings + files on disk) — `cases.go`,
  `APICaseDelete` (`api.go:139`).
- Directory upload (webkitdirectory toggle, `app.js:93`) and zip archives — backend
  `ingestMultipart` (`upload.go:256`, field name **`files`**, `.zip` or loose images),
  frontend in `web/templates/case_detail.html`.
- Upload a probe face to search AND reference an existing face (picker) — `search.html` +
  `FacesPickerHandler` (`search.go:57`) + `/api/v1/searches` with `probe_b64`/`query_face_id`.
- API docs template — `web/templates/docs.html` is already a complete REST reference; route
  `/docs` exists. Keep it, restyle only.
- Top-sorted best matches — search hits are stored and returned `ORDER BY score DESC` with
  `top_k`; score = `1 - cosine_distance`.
- Tag faces (per-user), download single images (`/img/:id` + `download` attr), case zip of
  tagged images, and **search-result zip filtered by a user-set score threshold** — the cutoff
  slider in `search_results.html` drives `?mode=score&min_score=X` on
  `/searches/:id/download` (`DownloadHandler`, `download.go:19`). "Set score to remove false
  positives" = this cutoff; do NOT build per-face exclusion persistence (YAGNI).
- Search over multiple selected cases — `case_ids[]` checkboxes in `search.html`; backend
  accepts arrays everywhere.

**The real gaps (what this plan implements):**
1. **Progress bar with reasonable refresh.** Today: full page reload every 4 s while a case is
   processing (`app.js:201-204`). No processed/total data exists anywhere. Needed: backend
   `processed_count` per case + a session-auth JSON status endpoint + JS polling (2 s) that
   updates a real progress bar, plus server-rendered mini bars on the dashboard.
2. **User stats** — "how many images have faces present and how many faces identified".
   Needed: aggregate numbers for the user's accessible cases on the dashboard (stat cards) +
   `GET /api/v1/my-stats` REST endpoint. (Admin global stats already exist at `/admin`.)
3. **"How face recognition works" template** — new page with disclaimer (app only *suggests*
   best matches; final word is always the user's), factors that lower scores (angles, age,
   significant body-fat loss/gain), and practical forensic-anthropological comparison guidance
   for reviewing significant matches. Full content is provided in Task 15 — copy it verbatim.
4. **Frontend rebuild** on Tailwind (must work fully offline: no CDN links, no webfonts, no
   external scripts) following the eUprava design system spec, with a light/dark switch.

**Environment:**
- Go at `/usr/local/go/bin` → `export PATH=$PATH:/usr/local/go/bin`.
- Node v24 + npm 11 available (`/usr/bin/node`). Tailwind is pinned to **v3.4** (classic
  `tailwind.config.js` workflow) — do NOT install tailwindcss@4, its CSS-first config breaks
  every command in this plan. One-time `npm install` needs internet; the built CSS is committed
  so the *app* runs offline forever after.
- Postgres/pgvector container `face_search_pg` on :5432 (db/user/pass: face_search/secret);
  Python pipeline service must be running fixed code on :8001.
- Test images: `test_images/faces_test.webp` (5 faces), `test_images/face_to_identify.webp`
  (1 face).

**Prerequisite — the previous plan.** The integration-test harness + `canAccessCase` bug fix
plan at `.hermes/plans/2026-10-28_164154-go-backend-integration-tests.md` may not have been
executed yet. Task 1 below makes it a hard prerequisite: this plan's backend tests live in the
same `integration_test.go` and reuse its helpers (`itNewUser`, `itCreateCase`, `itUploadZip`,
`itWaitReady`, `itAPIToken`).

**JS contract that MUST survive the restyle** (app.js hooks — keep every one of these exact):
- `<meta name="csrf">`, `<meta name="confirm-delete">` in head.
- `img[data-bboxes]` with JSON `[x,y,w,h]` arrays → bbox overlays.
- Buttons `[data-tagface="<faceId>"][data-on="0|1"]`; chip wrapper `.face-chip` (gets class
  `tagged`), flag span `.tag-flag`.
- `form.confirm-form[data-confirm]` for delete confirmations.
- Case detail: `#upfiles` (file input, name=`files`, multiple), `#pickfolder` button.
- Search page: `input[name="source"]` radios (`existing`/`probe`), `#picker-case`,
  `#picker-faces`, `#picked-face` (hidden input name=`query_face_id`).
- Results page: `#cutoff` range, `#cutoff-val`, `#dl-score` link, `.hit-card[data-score]`.
- Profile: `#copytok[data-tok]`.
- Processing indicator class `.badge-processing` (dashboard auto-refresh keys off it).

**Conventions:** TDD for every Go change (failing test → red → minimal fix → green → commit);
one commit per task; new i18n strings go ONLY in `web/i18n/en.json` (`T()` falls back to en,
then to the key itself — other languages need no changes).

## Architecture / proposed approach

Three layers of work. (1) Backend: add `processed_count` to case queries/JSON plus a small
session-auth JSON endpoint `/case/:id/status`, and a user-stats query exposed as dashboard data
+ `GET /api/v1/my-stats`; add the `/how-it-works` route/template. (2) Frontend foundation: pin
Tailwind 3.4, define all eUprava tokens as CSS custom properties with light + dark values in
one theme file, map them into `tailwind.config.js`, build a minified `web/static/css/tailwind.css`
once and commit it (offline), plus an `eds.css` component layer (buttons/cards/chips/status
labels/form fields/progress) written once and used everywhere. (3) Pages: rewrite templates
against the new classes, add the progress bar + theme switch to `app.js`, delete `app.css`.

## Step-by-step tasks

Set once in your shell (every task assumes this):
```bash
cd /home/parrot/Documents/face_search
export PATH=$PATH:/usr/local/go/bin
PY=/home/parrot/miniconda3/envs/face_search/bin/python
```

---

### Task 1 — Prerequisite: execute the previous plan (harness + bug fix) (5 min to check)

If `.hermes/plans/2026-10-28_164154-go-backend-integration-tests.md` has NOT been executed
yet, execute it in full now (its Tasks 1–14: restart fixed Python on :8001, docker-compose.yml,
integration harness, feature tests incl. the `canAccessCase` fix). Then verify with:

```bash
go test -run 'TestBootSmoke|TestShareCaseWithUser' ./... 2>&1 | tail -3
```

Expected (both PASS, no "SKIP integration tests" line):
```
ok  	facesearch	~5s
```

If you see `SKIP integration tests`, the Postgres/Python deps are down — fix per that plan's
Tasks 1–2 before continuing. If both tests already pass, skip straight to Task 2.

---

### Task 2 — Backend: `processed_count` + `/case/:id/status` JSON endpoint (TDD) (8 min)

**Step 1 — failing test.** Append to `integration_test.go`:

```go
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
```

Add `"encoding/json"` to the import block of `integration_test.go` (used by this test).

Run: `go test -run TestCaseProgressStatus ./... 2>&1 | tail -5`
Expected RED: compile error (`/case/:id/status` route doesn't exist → actually it compiles;
the test fails at runtime with `status endpoint=404`). Either way: FAIL. Do not commit yet.

**Step 2 — implement.** In `cases.go`:

(a) Add field to `CaseRow` (after `FaceCount int`, line ~46):
```go
	ProcessedCount int
```

(b) In `listAccessibleCases` SQL, replace the line
`SELECT c.id, c.owner_id, c.title, c.description, c.status, c.image_count, c.face_count, c.created_at,`
with:
```sql
SELECT c.id, c.owner_id, c.title, c.description, c.status, c.image_count, c.face_count, (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.width IS NOT NULL), c.created_at,
```
and extend the Scan (after `&cr.FaceCount`):
```go
		if err := rows.Scan(&cr.ID, &cr.OwnerID, &cr.Title, &cr.Description, &cr.Status, &cr.ImageCount, &cr.FaceCount, &cr.ProcessedCount, &cr.CreatedAt, &cr.IsOwner, &cr.OwnerName); err != nil {
```

(c) New handler (append near `CaseDetailPage`):
```go
// CaseStatusJSON returns machine-readable progress for the UI's polling loop.
func CaseStatusJSON(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	var cr CaseRow
	err := db.Pool.QueryRow(`SELECT id, owner_id, title, description, status, image_count, face_count,
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.width IS NOT NULL), created_at
		FROM cases c WHERE id=$1`, caseID).Scan(&cr.ID, &cr.OwnerID, &cr.Title, &cr.Description,
		&cr.Status, &cr.ImageCount, &cr.FaceCount, &cr.ProcessedCount, &cr.CreatedAt)
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.JSON(200, gin.H{"status": cr.Status, "image_count": cr.ImageCount,
		"processed_count": cr.ProcessedCount, "face_count": cr.FaceCount})
}
```

(d) In `routes.go`, inside the `auth` group (after the `/case/:id/download` line):
```go
		auth.GET("/case/:id/status", CaseStatusJSON)
```

(e) In `api.go`, add `"processed_count": cs.ProcessedCount,` to `caseJSON` (line ~74), and in
`APICaseGet`'s SELECT (line ~111) insert the same subquery after `face_count`:
```sql
(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.width IS NOT NULL),
```
with matching Scan addition `&cs.ProcessedCount,`.

Run: `go test -run TestCaseProgressStatus ./... 2>&1 | tail -5` → PASS. Commit:
```bash
git add cases.go routes.go api.go integration_test.go
git commit -m "feat: case processed_count + /case/:id/status JSON for progress polling"
```

---

### Task 3 — Backend: user stats (dashboard data + `GET /api/v1/my-stats`) (TDD) (6 min)

**Step 1 — failing test.** Append to `integration_test.go`:

```go
func TestMyStats(t *testing.T) {
	c, u := itNewUser(t, "IT Stats")
	caseID := itCreateCase(t, c, "IT stats "+u)
	tok := itAPIToken(t, itUserID(t, u))

	multi, _ := os.ReadFile("test_images/faces_test.webp")      // 5 faces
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
```

Run: `go test -run TestMyStats ./... 2>&1 | tail -5` → RED (404 on /api/v1/my-stats).

**Step 2 — implement.** In `cases.go`, add a shared helper + wire the dashboard:

```go
// userFaceStats aggregates image/face counts over all cases accessible to userID.
func userFaceStats(userID int64) (images, withFaces, faces int64) {
	cases, _ := listAccessibleCases(userID)
	if len(cases) == 0 {
		return 0, 0, 0
	}
	ids := make([]string, 0, len(cases))
	for _, cs := range cases {
		ids = append(ids, cs.ID)
	}
	db.Pool.QueryRow(`SELECT count(*), count(*) FILTER (WHERE face_count > 0), coalesce(sum(face_count),0)::bigint
		FROM images WHERE case_id = ANY($1::uuid[])`, ids).Scan(&images, &withFaces, &faces)
	return images, withFaces, faces
}
```

In `DashboardPage` add before `renderPage`:
```go
	imagesN, withFacesN, facesN := userFaceStats(u.ID)
```
and pass `"ImagesWithFaces": withFacesN, "TotalFaces": facesN, "TotalImages": imagesN,` in the gin.H.

The styled stat cards land in Task 9 — but THIS task must make the test green now: insert this
exact temporary block into `web/templates/dashboard.html`, immediately after the
`{{if .Err}}<div class="banner-error">…</div>{{end}}` line (Task 9 replaces it with the styled
cards, keeping both class hooks):
```html
<span class="stat-images-with-faces">{{.ImagesWithFaces}}</span> <span class="stat-total-faces">{{.TotalFaces}}</span>
```

In `api.go`, new handler + route:
```go
func APIMyStats(c *gin.Context) {
	u := apiUser(c)
	images, withFaces, faces := userFaceStats(u.ID)
	cases, _ := listAccessibleCases(u.ID)
	c.JSON(200, gin.H{"cases": len(cases), "images": images,
		"images_with_faces": withFaces, "faces": faces})
}
```
In `routes.go` api group: `api.GET("/my-stats", APIMyStats)` (place before `/stats`).

Run: `go test -run TestMyStats ./... 2>&1 | tail -5` → PASS. Commit:
```bash
git add cases.go api.go routes.go integration_test.go web/templates/dashboard.html
git commit -m "feat: user face stats on dashboard + GET /api/v1/my-stats"
```

---

### Task 4 — Backend: `/how-it-works` route + handler (TDD) (3 min)

**Step 1 — failing test.** Append to `integration_test.go`:

```go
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
```

Run → RED (404). **Step 2:** in `routes.go`:
```go
func HowItWorksPage(c *gin.Context) { renderPage(c, 200, "how_it_works", gin.H{}) }
```
and inside the `auth` group: `auth.GET("/how-it-works", HowItWorksPage)` (next to `/docs`).

The template itself is Task 15; for THIS task create a stub `web/templates/how_it_works.html`:
```html
{{define "how_it_works"}}
{{template "head" .}}
<h1>How face recognition works</h1>
<p>The final decision always rests with the user. Forensic comparison guidance and body fat
effects are documented here.</p>
{{template "pagefoot" .}}
{{end}}
```

Run → PASS. Commit: `git commit -am "feat: /how-it-works route + stub template"`

---

### Task 5 — Frontend foundation: Tailwind 3.4 offline build pipeline (6 min)

Create `package.json` at repo root:
```json
{
  "name": "facesearch-web",
  "private": true,
  "scripts": {
    "build:css": "tailwindcss -i web/static/css/input.css -o web/static/css/tailwind.css --minify"
  },
  "devDependencies": {
    "tailwindcss": "^3.4.0"
  }
}
```

Create `web/static/css/input.css`:
```css
@import "./theme.css";
@tailwind base;
@tailwind components;
@tailwind utilities;
@import "./eds.css";
```

Create `tailwind.config.js` at repo root:
```js
/** eUprava (eds-angular) design tokens — all colors resolve to CSS variables so the
 *  light/dark switch works without any dark: variants in templates. */
const v = (name) => `rgb(var(--c-${name}) / <alpha-value>)`;

module.exports = {
  content: ["./web/templates/**/*.html", "./web/static/app.js"],
  darkMode: "class",
  theme: {
    extend: {
      colors: {
        surface: v("surface"), "on-surface": v("on-surface"),
        "surface-lowest": v("surface-lowest"), "surface-low": v("surface-low"),
        "surface-container": v("surface-container"), "surface-high": v("surface-high"),
        "surface-highest": v("surface-highest"),
        "surface-variant": v("surface-variant"), "on-surface-variant": v("on-surface-variant"),
        primary: v("primary"), "on-primary": v("on-primary"),
        "primary-container": v("primary-container"), "on-primary-container": v("on-primary-container"),
        secondary: v("secondary"), "on-secondary": v("on-secondary"),
        "secondary-container": v("secondary-container"), "on-secondary-container": v("on-secondary-container"),
        tertiary: v("tertiary"), "on-tertiary": v("on-tertiary"),
        "tertiary-container": v("tertiary-container"), "on-tertiary-container": v("on-tertiary-container"),
        error: v("error"), "on-error": v("on-error"),
        "error-container": v("error-container"), "on-error-container": v("on-error-container"),
        success: v("success"), warning: v("warning"), info: v("info"), "on-info": v("on-info"),
        outline: v("outline"), "outline-variant": v("outline-variant"),
        "inverse-surface": v("inverse-surface"), "inverse-on-surface": v("inverse-on-surface"),
        "brand-navy": "#003964", "brand-red": "#E31E30",
      },
      fontFamily: {
        // Orto RNIDS is licensed/custom and unavailable offline — spec-mandated fallback stack.
        sans: ["system-ui", "Roboto", "Arial", "sans-serif"],
      },
      screens: { sm: "600px", md: "905px", lg: "1240px", xl: "1440px" },
      borderRadius: { eds: "8px", field: "6px" },
      boxShadow: {
        "eds-1": "0 1px 3px rgba(0,0,0,.12), 0 1px 2px rgba(0,0,0,.14)",
        "eds-2": "0 2px 6px rgba(0,0,0,.14), 0 1px 2px rgba(0,0,0,.12)",
        "eds-hover": "0 4px 8px 3px rgba(0,0,0,.15)",
      },
      maxWidth: { container: "1200px" },
    },
  },
};
```

Then build and verify (one-time internet for npm install):
```bash
npm install --no-audit --no-fund
npm run build:css
ls -la web/static/css/tailwind.css   # expected: exists, > 10 KB
grep -c "bg-primary" web/static/css/tailwind.css   # expected: >= 1 (utility generated)
```

Commit: `git add package.json package-lock.json tailwind.config.js web/static/css/input.css && git commit -m "build: offline Tailwind 3.4 pipeline with eUprava token config"`
(`theme.css` and `eds.css` land in Task 6 — the build above will fail until they exist, so run
the npm/build steps at the END of Task 6 instead; here just create the three files.)

---

### Task 6 — Frontend foundation: eUprava theme tokens (light+dark) + component layer (10 min)

Create `web/static/css/theme.css` — every token as an RGB triplet so Tailwind's
`<alpha-value>` works. Light values are the spec; dark values use the spec's shipped anchors
(`#A1CAFD`, `#111418`, `#E1E2E8`) with M3-consistent derivations:

```css
/* eUprava design tokens — light (default) */
:root {
  --c-surface: 248 249 255;            /* #F8F9FF page canvas */
  --c-on-surface: 25 28 32;            /* #191C20 ink */
  --c-surface-lowest: 255 255 255;     /* elevated cards, inputs */
  --c-surface-low: 242 243 250;
  --c-surface-container: 236 238 244;
  --c-surface-high: 230 232 238;
  --c-surface-highest: 225 226 232;
  --c-surface-variant: 221 227 234;    /* #DDE3EA */
  --c-on-surface-variant: 65 72 77;    /* #41484D secondary text */
  --c-primary: 54 97 142;              /* #36618E deep government blue */
  --c-on-primary: 255 255 255;
  --c-primary-container: 209 228 255;  /* #D1E4FF */
  --c-on-primary-container: 26 73 117; /* #1A4975 */
  --c-secondary: 144 74 71;            /* #904A47 terracotta */
  --c-on-secondary: 255 255 255;
  --c-secondary-container: 255 218 215;/* #FFDAD7 */
  --c-on-secondary-container: 115 51 49;
  --c-tertiary: 24 101 132;            /* #186584 teal-cyan */
  --c-on-tertiary: 255 255 255;
  --c-tertiary-container: 193 232 255; /* #C1E8FF */
  --c-on-tertiary-container: 0 77 103;
  --c-error: 186 26 26;                /* #BA1A1A */
  --c-on-error: 255 255 255;
  --c-error-container: 255 218 214;    /* #FFDAD6 */
  --c-on-error-container: 147 0 10;
  --c-success: 129 199 132;            /* #81C784 */
  --c-warning: 255 193 7;              /* #FFC107 */
  --c-info: 100 181 246;               /* #64B5F6 */
  --c-on-info: 0 49 90;
  --c-outline: 113 120 126;            /* #71787E */
  --c-outline-variant: 193 199 206;    /* #C1C7CE dividers/borders */
  --c-inverse-surface: 46 49 53;
  --c-inverse-on-surface: 239 240 247;
}

/* eUprava design tokens — dark (class .dark on <html>) */
.dark {
  --c-surface: 17 20 24;               /* #111418 spec anchor */
  --c-on-surface: 225 226 232;         /* #E1E2E8 spec anchor */
  --c-surface-lowest: 28 31 36;
  --c-surface-low: 24 27 32;
  --c-surface-container: 30 33 39;
  --c-surface-high: 36 39 45;
  --c-surface-highest: 42 45 51;
  --c-surface-variant: 82 89 96;
  --c-on-surface-variant: 193 199 206;
  --c-primary: 161 202 253;            /* #A1CAFD spec anchor */
  --c-on-primary: 7 42 74;
  --c-primary-container: 15 61 107;
  --c-on-primary-container: 209 228 255;
  --c-secondary: 224 168 163;
  --c-on-secondary: 61 24 21;
  --c-secondary-container: 92 46 43;
  --c-on-secondary-container: 255 218 215;
  --c-tertiary: 143 208 234;
  --c-on-tertiary: 0 47 63;
  --c-tertiary-container: 0 77 103;
  --c-on-tertiary-container: 193 232 255;
  --c-error: 242 184 181;
  --c-on-error: 96 20 16;
  --c-error-container: 95 26 26;
  --c-on-error-container: 255 218 214;
  --c-success: 154 209 155;
  --c-warning: 255 193 7;
  --c-info: 144 202 249;
  --c-on-info: 0 49 90;
  --c-outline: 148 155 162;
  --c-outline-variant: 74 80 86;
  --c-inverse-surface: 239 240 247;
  --c-inverse-on-surface: 46 49 53;
}

html { font-family: system-ui, Roboto, Arial, sans-serif; letter-spacing: 0.02857em; }
body { @apply bg-surface text-on-surface antialiased; }
```

Create `web/static/css/eds.css` — the component layer (write once, use everywhere). This is
the whole "taste" of the app in one file:

```css
@layer components {
  /* ---------- buttons (M3: filled / tonal / outlined / text) ---------- */
  .btn { @apply inline-flex items-center justify-center gap-2 rounded-md font-medium
    transition-colors duration-150 select-none cursor-pointer disabled:opacity-[.38]
    disabled:pointer-events-none focus-visible:outline focus-visible:outline-2
    focus-visible:outline-primary focus-visible:outline-offset-2; }
  .btn { min-height: 40px; padding: 0 16px; font-size: 14px; letter-spacing: 0.4px; }
  .btn-sm { min-height: 32px; padding: 0 10px; font-size: 12px; }
  .btn-lg { min-height: 44px; padding: 0 24px; font-size: 16px; }
  .btn-filled { @apply bg-primary text-on-primary hover:brightness-95; }
  .btn-tonal  { @apply bg-primary-container text-on-primary-container hover:brightness-95; }
  .btn-secondary { @apply bg-secondary text-on-secondary hover:brightness-95; }
  .btn-error  { @apply bg-error text-on-error hover:brightness-95; }
  .btn-outlined { @apply border outline-none text-primary bg-transparent hover:bg-primary/10;
    border-color: rgb(var(--c-outline)); }
  .btn-text   { @apply text-primary bg-transparent hover:bg-primary/10; padding-left: 8px; padding-right: 8px; }

  /* ---------- cards (elevated / filled / outlined) ---------- */
  .card-elevated { @apply rounded-eds bg-surface-lowest shadow-eds-1 flex flex-col; }
  .card-filled   { @apply rounded-eds bg-surface-container flex flex-col; }
  .card-outlined { @apply rounded-eds border bg-transparent flex flex-col;
    border-color: rgb(var(--c-outline-variant)); }
  .card-pad      { padding: 16px; }
  .card-title    { font-size: 18px; font-weight: 500; margin-bottom: 8px; }
  .card-link     { @apply transition-shadow duration-200 hover:shadow-eds-hover; }

  /* ---------- chips (case selection, tags) ---------- */
  .chip { @apply inline-flex items-center gap-2 rounded-eds min-h-[32px] px-3 text-sm font-medium
    border cursor-pointer transition-all duration-200 active:scale-[.98];
    border-color: rgb(var(--c-outline-variant)); }
  .chip input { accent-color: rgb(var(--c-primary)); width: 16px; height: 16px; }
  .chip:hover { background: rgb(var(--c-primary) / 0.08); }

  /* ---------- status labels (pills with dot) ---------- */
  .status-label { @apply inline-flex items-center gap-2 rounded-full px-3 py-1 text-xs font-semibold; }
  .status-label::before { content: ""; width: 8px; height: 8px; border-radius: 9999px; background: currentColor; }
  .status-ready       { @apply bg-success/25 text-on-surface; }
  .status-processing  { @apply bg-primary-container text-on-primary-container; }
  .status-error       { @apply bg-error-container text-on-error-container; }

  /* ---------- form fields (48px, 6px radius, focus ring without reflow) ---------- */
  .form-field { display: block; margin-bottom: 16px; }
  .form-label { display: block; font-size: 12px; font-weight: 500; margin-bottom: 4px;
    color: rgb(var(--c-on-surface-variant)); }
  .form-input { @apply w-full rounded-field bg-surface-lowest text-on-surface px-3 outline-none;
    height: 48px; font-size: 14px; border: 1px solid rgb(var(--c-outline)); transition: border-color .15s, box-shadow .15s; }
  textarea.form-input { height: auto; min-height: 72px; padding-top: 10px; }
  .form-input:hover { border-color: rgb(var(--c-on-surface) / 0.6); }
  .form-input:focus { border-color: rgb(var(--c-primary)); box-shadow: inset 0 0 0 2px rgb(var(--c-primary) / 0.35); }

  /* ---------- tables (admin, dense M3) ---------- */
  .table-eds { @apply w-full text-sm; border-collapse: collapse; }
  .table-eds th { @apply text-left font-medium py-2 px-3; background: rgb(0 0 0 / 0.04); }
  .dark .table-eds th { background: rgb(255 255 255 / 0.06); }
  .table-eds td { @apply py-2 px-3 border-b; border-color: rgb(var(--c-outline-variant)); }
  .table-eds tr:hover td { background: rgb(0 0 0 / 0.04); }

  /* ---------- progress bar (case processing) ---------- */
  .progress-track { @apply w-full rounded-full overflow-hidden; height: 8px;
    background: rgb(var(--c-surface-high)); }
  .progress-bar   { @apply h-full rounded-full transition-[width] duration-500;
    background: rgb(var(--c-primary)); width: 0%; }

  /* ---------- face bbox overlay (drawn by app.js) ---------- */
  .bbox { position: absolute; border: 2px solid rgb(var(--c-info)); box-shadow: 0 0 0 1px rgb(0 0 0 / .35); pointer-events: none; }

  /* ---------- misc ---------- */
  .muted   { color: rgb(var(--c-on-surface-variant)); }
  .page-head { @apply flex items-end justify-between gap-4 mb-6; }
  .page-title { font-size: 28px; line-height: 32px; font-weight: 700; }
  .section-title { @apply text-base font-semibold mt-8 mb-3; }
  .banner-error { @apply rounded-eds px-4 py-3 text-sm my-4; background: rgb(var(--c-error-container)); color: rgb(var(--c-on-error-container)); }
}
```

Now run the build (from Task 5) and verify:
```bash
npm install --no-audit --no-fund   # if not done yet
npm run build:css
ls -la web/static/css/tailwind.css            # expected: > 10 KB
grep -c "progress-bar" web/static/css/tailwind.css   # expected: >= 1
```

Commit: `git add web/static/css/theme.css web/static/css/eds.css web/static/css/tailwind.css && git commit -m "style: eUprava tokens (light+dark) + component layer, built offline Tailwind CSS"`

---

### Task 7 — Layout rewrite + light/dark switch (8 min)

Replace `web/templates/layout.html` entirely with:

```html
{{define "head"}}<!DOCTYPE html>
<html lang="{{.Lang}}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>FaceSearch</title>
<script>/* theme before paint — no flash */(function(){var s=null;try{s=localStorage.getItem("fs_theme")}catch(e){}if(s==="dark"||(!s&&window.matchMedia("(prefers-color-scheme: dark)").matches)){document.documentElement.classList.add("dark")}})();</script>
<link rel="stylesheet" href="/static/css/tailwind.css">
{{if .CSRF}}<meta name="csrf" content="{{.CSRF}}">{{end}}
<meta name="confirm-delete" content="{{.L.T "confirm_delete"}}">
</head>
<body class="min-h-screen flex flex-col">
<header class="bg-surface-lowest shadow-eds-1 sticky top-0 z-20">
  <div class="max-w-container mx-auto px-4 h-16 flex items-center gap-6">
    <a href="/" class="flex items-center gap-2 font-bold text-lg" style="color:rgb(var(--c-primary))">
      <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="9"/><circle cx="12" cy="12" r="3.5" fill="currentColor" stroke="none"/></svg>
      FaceSearch
    </a>
    {{if .User}}
    <nav class="flex items-center gap-1 text-sm font-medium flex-1">
      <a href="/" class="px-3 py-2 rounded-md hover:bg-primary/10">{{.L.T "nav_dashboard"}}</a>
      <a href="/search" class="px-3 py-2 rounded-md hover:bg-primary/10">{{.L.T "nav_search"}}</a>
      {{if eq .User.Role "admin"}}<a href="/admin" class="px-3 py-2 rounded-md hover:bg-primary/10">{{.L.T "nav_admin"}}</a>{{end}}
      <a href="/docs" class="px-3 py-2 rounded-md hover:bg-primary/10">{{.L.T "nav_docs"}}</a>
      <a href="/how-it-works" class="px-3 py-2 rounded-md hover:bg-primary/10">{{.L.T "nav_how_it_works"}}</a>
    </nav>
    <div class="flex items-center gap-3">
      <button id="theme-toggle" type="button" aria-label="{{.L.T "toggle_theme"}}"
        class="w-10 h-10 rounded-full flex items-center justify-center hover:bg-primary/10 text-on-surface-variant">
        <svg id="icon-moon" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z"/></svg>
        <svg id="icon-sun" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" class="hidden"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>
      </button>
      <span class="text-sm font-medium" title="{{.User.Username}}">{{.User.Name}}</span>
      <form method="get" action="/lang">
        <select name="code" onchange="this.form.submit()" aria-label="{{.L.T "language"}}"
          class="rounded-field border px-2 py-1 text-sm bg-surface-lowest outline-none" style="border-color:rgb(var(--c-outline-variant))">
          {{range .Langs}}<option value="{{.Code}}"{{if eq .Code $.Lang}} selected{{end}}>{{.Name}}</option>
          {{end}}
        </select>
      </form>
      <a href="/profile" class="btn btn-text btn-sm">{{.L.T "nav_profile"}}</a>
      <form method="post" action="/logout"><input type="hidden" name="csrf" value="{{.CSRF}}">
        <button class="btn btn-outlined btn-sm">{{.L.T "logout"}}</button></form>
    </div>
    {{end}}
  </div>
</header>
<main class="flex-1 w-full max-w-container mx-auto px-4 py-6">
{{end}}

{{define "pagefoot"}}
</main>
<footer class="py-6 text-center text-xs muted">FaceSearch · InsightFace + ArcFace · pgvector · © {{.Year}}</footer>
<script src="/static/app.js"></script>
</body>
</html>{{end}}
```

Add to `web/static/app.js` — insert at the very top of the IIFE (after `"use strict";`):

```js
  /* ---------- theme toggle (light/dark) ---------- */
  var themeBtn = document.getElementById("theme-toggle");
  function syncThemeIcons() {
    var dark = document.documentElement.classList.contains("dark");
    var moon = document.getElementById("icon-moon"), sun = document.getElementById("icon-sun");
    if (moon && sun) { moon.classList.toggle("hidden", dark); sun.classList.toggle("hidden", !dark); }
  }
  if (themeBtn) {
    themeBtn.addEventListener("click", function () {
      var root = document.documentElement;
      root.classList.toggle("dark");
      try { localStorage.setItem("fs_theme", root.classList.contains("dark") ? "dark" : "light"); } catch (e) {}
      syncThemeIcons();
    });
  }
  syncThemeIcons();
```

Add i18n keys to `web/i18n/en.json` (merge into the existing JSON object — do not break it):
```json
"nav_how_it_works": "How it works",
"toggle_theme": "Toggle light/dark theme"
```

Verify: `go test -run TestBootSmoke ./... 2>&1 | tail -3` → PASS (login page renders with the new
layout; it asserts status 200 + contains "password"). Also confirm no external URLs leaked in:
```bash
grep -rn 'src="http\|href="http' web/templates/ || echo "offline OK"
```
Expected: `offline OK`. Commit: `git commit -am "ui: eUprava layout with light/dark switch"`

---

### Task 8 — app.js: progress polling (replaces the 4 s full-reload) (5 min)

In `web/static/app.js`, REPLACE this block (lines ~201-204):
```js
  /* ---------- auto-refresh while a case is processing ---------- */
  if (document.querySelector(".badge-processing")) {
    setTimeout(function () { location.reload(); }, 4000);
  }
```
with:
```js
  /* ---------- progress polling (case detail) — 2 s interval, no full reloads ---------- */
  var prog = document.getElementById("progress");
  if (prog && prog.getAttribute("data-status") === "processing") {
    var caseId = prog.getAttribute("data-case-id");
    var pbar = document.getElementById("progress-bar");
    var ptxt = document.getElementById("progress-text");
    function tick() {
      fetch("/case/" + encodeURIComponent(caseId) + "/status", { headers: { "Accept": "application/json" } })
        .then(function (r) { if (!r.ok) throw new Error(r.status); return r.json(); })
        .then(function (d) {
          var total = d.image_count || 0, done = d.processed_count || 0;
          var pct = total ? Math.round((done / total) * 100) : 0;
          if (pbar) pbar.style.width = pct + "%";
          if (ptxt) ptxt.textContent = done + " / " + total + " (" + pct + "%)";
          if (d.status === "ready" || d.status === "error") { location.reload(); return; }
          setTimeout(tick, 2000);
        })
        .catch(function () { setTimeout(tick, 5000); }); // transient failure: back off, keep trying
    }
    tick();
  }

  /* ---------- dashboard auto-refresh while ANY case is processing (5 s) ---------- */
  if (document.querySelector(".badge-processing")) {
    setTimeout(function () { location.reload(); }, 5000);
  }
```

Verify: `go test ./... 2>&1 | tail -3` → ok (JS isn't unit-tested; the harness tests still pass).
Commit: `git commit -am "ui: progress polling at 2s intervals instead of full reload"`

---

### Task 9 — Dashboard restyle with stat cards + mini progress bars (8 min)

Replace `web/templates/dashboard.html` entirely with:

```html
{{define "dashboard"}}
{{template "head" .}}
<div class="page-head">
  <h1 class="page-title">{{.L.T "dash_title"}}</h1>
</div>
{{if .Err}}<div class="banner-error">{{.L.P "err" .Err}}</div>{{end}}

<!-- user stats: images with faces present + faces identified -->
<section class="grid grid-cols-2 md:grid-cols-4 gap-4 mb-6">
  <div class="card-elevated card-pad"><div class="text-xs muted uppercase tracking-wide">{{.L.T "stat_cases"}}</div>
    <div class="text-3xl font-bold mt-1">{{add .MyCount .SharedCount}}</div></div>
  <div class="card-elevated card-pad stat-images-with-faces"><div class="text-xs muted uppercase tracking-wide">{{.L.T "stat_images_with_faces"}}</div>
    <div class="text-3xl font-bold mt-1">{{.ImagesWithFaces}}</div></div>
  <div class="card-elevated card-pad stat-total-faces"><div class="text-xs muted uppercase tracking-wide">{{.L.T "stat_total_faces"}}</div>
    <div class="text-3xl font-bold mt-1">{{.TotalFaces}}</div></div>
  <div class="card-elevated card-pad"><div class="text-xs muted uppercase tracking-wide">{{.L.T "images_label"}}</div>
    <div class="text-3xl font-bold mt-1">{{.TotalImages}}</div></div>
</section>

<section class="card-elevated card-pad mb-6">
  <h2 class="card-title">{{.L.T "new_case"}}</h2>
  <form method="post" action="/cases" class="flex flex-col md:flex-row gap-3">
    <input type="text" name="title" placeholder="{{.L.T "case_title_ph"}}" required maxlength="120" class="form-input md:w-64 !mb-0">
    <input type="text" name="description" placeholder="{{.L.T "case_desc_ph"}}" maxlength="300" class="form-input flex-1 !mb-0">
    <button class="btn btn-filled">{{.L.T "create_case"}}</button>
  </form>
</section>

{{if not .Cases}}<div class="card-outlined card-pad text-center muted py-8">{{.L.T "no_cases_yet"}}</div>{{end}}

<section>
  <h2 class="section-title">{{.L.T "my_cases"}} <span class="chip !cursor-default">{{.MyCount}}</span></h2>
  <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
    {{range .Cases}}{{if .IsOwner}}
    <a href="/case/{{.ID}}" class="card-elevated card-link card-pad block">
      <div class="font-medium text-base">{{.Title}}</div>
      {{if .Description}}<div class="muted text-sm mt-1 line-clamp-2">{{.Description}}</div>{{end}}
      <div class="flex items-center gap-3 mt-3 flex-wrap">
        <span class="status-label status-{{.Status}}">{{if eq .Status "processing"}}{{$.L.T "status_processing"}}{{else if eq .Status "error"}}{{$.L.T "status_error"}}{{else}}{{$.L.T "status_ready"}}{{end}}</span>
        <span class="muted text-xs">{{.ImageCount}} {{$.L.T "images_label"}} · {{.FaceCount}} {{$.L.T "faces_label"}}</span>
      </div>
      {{if eq .Status "processing"}}
      <div class="mt-3"><div class="progress-track"><div class="progress-bar" style="width:{{pct .ProcessedCount .ImageCount}}%"></div></div></div>
      {{end}}
    </a>
    {{end}}{{end}}
  </div>
</section>

<section>
  <h2 class="section-title">{{.L.T "shared_with_me"}} <span class="chip !cursor-default">{{.SharedCount}}</span></h2>
  <div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
    {{range .Cases}}{{if not .IsOwner}}
    <a href="/case/{{.ID}}" class="card-elevated card-link card-pad block">
      <div class="font-medium text-base">{{.Title}}</div>
      <div class="flex items-center gap-3 mt-3 flex-wrap">
        <span class="status-label status-{{.Status}}">{{if eq .Status "processing"}}{{$.L.T "status_processing"}}{{else if eq .Status "error"}}{{$.L.T "status_error"}}{{else}}{{$.L.T "status_ready"}}{{end}}</span>
        <span class="muted text-xs">{{.OwnerName}} · {{.ImageCount}} {{$.L.T "images_label"}} · {{.FaceCount}} {{$.L.T "faces_label"}}</span>
      </div>
    </a>
    {{end}}{{end}}
  </div>
</section>
{{template "pagefoot" .}}
{{end}}
```

The template uses two helpers that don't exist yet — add them to `loadTemplates`'s FuncMap in
`routes.go`:
```go
func loadTemplates(dir string, st *I18nStore) (*template.Template, error) {
	funcs := template.FuncMap{
		"bytes": humanBytes,
		"add":   func(a, b int) int { return a + b },
		"pct":   func(done, total int) int { if total <= 0 { return 0 }; p := done * 100 / total; if p > 100 { p = 100 }; return p },
	}
	return template.New("").Funcs(funcs).ParseGlob(filepath.Join(dir, "*.html"))
}
```

Add i18n keys to `web/i18n/en.json`:
```json
"stat_cases": "Cases",
"stat_images_with_faces": "Images with faces",
"stat_total_faces": "Faces identified"
```

Verify: `go test -run TestMyStats ./... 2>&1 | tail -3` → PASS (it asserts the stat cards).
Commit: `git commit -am "ui: dashboard with eUprava stat cards + mini progress bars"`

---

### Task 10 — Case detail restyle with live progress bar (8 min)

Replace `web/templates/case_detail.html` entirely with:

```html
{{define "case_detail"}}
{{template "head" .}}
<p><a href="/" class="text-sm font-medium hover:underline" style="color:rgb(var(--c-primary))">← {{.L.T "back_to_dashboard"}}</a></p>
<div class="page-head mt-2">
  <div>
    <h1 class="page-title">{{.Case.Title}}</h1>
    {{if .Case.Description}}<p class="muted text-sm mt-1">{{.Case.Description}}</p>{{end}}
    <span class="status-label status-{{.Case.Status}} mt-2 inline-flex">{{if eq .Case.Status "processing"}}{{.L.T "status_processing"}}{{else if eq .Case.Status "error"}}{{.L.T "status_error"}}{{else}}{{.L.T "status_ready"}}{{end}}</span>
  </div>
  <div class="flex gap-2">
    {{if .Case.IsOwner}}
    <form method="post" action="/case/{{.Case.ID}}/delete" class="confirm-form"><input type="hidden" name="csrf" value="{{.CSRF}}">
      <button class="btn btn-error">{{.L.T "case_delete"}}</button></form>
    {{end}}
  </div>
</div>

{{if .UpErr}}<div class="banner-error">{{.L.P "up_err" .UpErr}}</div>{{end}}
{{if .ShareErr}}<div class="banner-error">{{.L.P "share_err" .ShareErr}}</div>{{end}}

<!-- live progress: polled by app.js every 2 s while processing -->
<div id="progress" data-case-id="{{.Case.ID}}" data-status="{{.Case.Status}}"
     class="card-elevated card-pad mb-6 {{if ne .Case.Status "processing"}}hidden{{end}}">
  <div class="flex items-center justify-between text-sm font-medium mb-2">
    <span>{{.L.T "progress_processing"}}</span>
    <span id="progress-text" class="muted">{{.Case.ProcessedCount}} / {{.Case.ImageCount}}</span>
  </div>
  <div class="progress-track"><div id="progress-bar" class="progress-bar" style="width:{{pct .Case.ProcessedCount .Case.ImageCount}}%"></div></div>
</div>

<div class="grid grid-cols-1 lg:grid-cols-3 gap-4 mb-6">
  <form method="post" action="/case/{{.Case.ID}}/upload" enctype="multipart/form-data" class="card-elevated card-pad lg:col-span-2">
    <h2 class="card-title">{{.L.T "upload_images"}}</h2>
    <p class="muted text-sm mb-3">{{.L.T "upload_hint"}}</p>
    <div class="flex items-center gap-3 flex-wrap">
      <input type="file" id="upfiles" name="files" multiple accept=".zip,.jpg,.jpeg,.png,.webp,.bmp" class="text-sm file:mr-3 file:rounded-md file:border-0 file:bg-primary-container file:px-4 file:py-2 file:text-sm file:font-medium file:text-on-primary-container">
      <button type="button" class="btn btn-outlined" id="pickfolder">{{.L.T "upload_folder_btn"}}</button>
      <button class="btn btn-filled">{{.L.T "add"}}</button>
    </div>
  </form>

  {{if .Case.IsOwner}}
  <section class="card-elevated card-pad">
    <h2 class="card-title">{{.L.T "share_access"}}</h2>
    <form method="post" action="/case/{{.Case.ID}}/share" class="flex gap-2">
      <input type="hidden" name="csrf" value="{{.CSRF}}">
      <input type="text" name="username" pattern="[0-9]{6}" maxlength="6" inputmode="numeric" placeholder="{{.L.T "share_username_ph"}}" required class="form-input !mb-0 flex-1 min-w-0">
      <button class="btn btn-filled">{{.L.T "add_share"}}</button>
    </form>
    {{if .Shares}}
    <ul class="mt-3 space-y-2 text-sm">
      {{range .Shares}}<li class="flex items-center justify-between gap-2"><span>{{.Username}}{{if .Name}} · {{.Name}}{{end}}</span>
        <form method="post" action="/case/{{$.Case.ID}}/unshare"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="user_id" value="{{.UserID}}">
          <button class="btn btn-text btn-sm">{{$.L.T "remove"}}</button></form></li>{{end}}
    </ul>
    {{else}}<p class="muted text-sm mt-3">—</p>{{end}}
  </section>
  {{end}}

  <a href="/case/{{.Case.ID}}/download" class="card-filled card-pad flex items-center justify-between hover:brightness-95 transition">
    <span class="font-medium">{{.L.T "download_tagged"}}</span><span aria-hidden="true">⬇</span>
  </a>
</div>

{{if not .Images}}<div class="card-outlined card-pad text-center muted py-8">{{.L.T "no_cases_yet"}}</div>{{end}}

<div class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4">
  {{range $im := .Images}}
  <figure class="card-elevated overflow-hidden">
    <div class="relative bg-surface-high">
      <img src="{{$im.URL}}" alt="{{$im.Filename}}" loading="lazy" class="w-full h-auto block"
           data-bboxes='[{{range $i, $f := $im.Faces}}{{if $i}}, {{end}}[{{$f.BBoxX}}, {{$f.BBoxY}}, {{$f.BBoxW}}, {{$f.BBoxH}}]{{end}}]'
           data-w="{{$im.Width}}" data-h="{{$im.Height}}">
    </div>
    <figcaption class="p-3 flex items-center justify-between gap-2 text-sm">
      <span class="muted truncate" title="{{$im.Filename}}">{{$im.Filename}}</span>
      <a href="{{$im.URL}}" download class="btn btn-outlined btn-sm shrink-0">{{.L.T "open"}}</a>
    </figcaption>
    {{if not $im.Faces}}<div class="px-3 pb-3 muted text-xs">{{$.L.T "no_faces_found"}}</div>{{end}}
    <ul class="p-3 pt-0 space-y-2">
      {{range $f := $im.Faces}}
      <li class="face-chip{{if $f.Tagged}} tagged{{end}} flex items-center gap-2 rounded-eds px-2 py-1.5" data-face="{{$f.ID}}" style="background:rgb(var(--c-surface-container))">
        <span class="text-xs font-semibold tabular-nums px-2 py-0.5 rounded-full" title="{{$.L.T "face_score"}}" style="background:rgb(var(--c-primary-container));color:rgb(var(--c-on-primary-container))">{{printf "%.3f" $f.Score}}</span>
        {{if $f.Tagged}}<span class="tag-flag text-xs font-medium" style="color:rgb(var(--c-tertiary))">✓ {{$.L.T "tagged_by_you"}}</span>{{end}}
        <button class="btn btn-sm {{if $f.Tagged}}btn-outlined{{else}}btn-tonal{{end}}" data-tagface="{{$f.ID}}" data-on="{{if $f.Tagged}}1{{else}}0{{end}}">
          {{if $f.Tagged}}{{$.L.T "untag_face"}}{{else}}{{$.L.T "tag_face"}}{{end}}</button>
        <a href="/search?face_id={{$f.ID}}" class="btn btn-text btn-sm ml-auto" title="{{$.L.T "search_this_face"}}">⌕</a>
      </li>
      {{end}}
    </ul>
  </figure>
  {{end}}
</div>
{{template "pagefoot" .}}
{{end}}
```

Add i18n keys to `web/i18n/en.json`:
```json
"progress_processing": "Processing images…",
"upload_folder_btn": "Choose folder…"
```

Verify: `go test -run TestCaseProgressStatus ./... 2>&1 | tail -3` → PASS. Commit:
`git commit -am "ui: case detail restyle with live progress bar"`

---

### Task 11 — Search page restyle (multi-case select + probe/existing source) (6 min)

Rewrite `web/templates/search.html` keeping EVERY form field name/id from the JS contract.
Structure (use these exact elements; layout classes are yours within the eUprava vocabulary):

```html
{{define "search"}}
{{template "head" .}}
<div class="page-head"><h1 class="page-title">{{.L.T "search_title"}}</h1>
  <p class="muted text-sm mb-6 w-full -mt-4">{{.L.T "select_cases_hint"}}</p></div>
{{if .Err}}<div class="banner-error">{{.L.P "serr" .Err}}</div>{{end}}

<form method="post" action="/searches" enctype="multipart/form-data" id="searchform">
  <input type="hidden" name="csrf" value="{{.CSRF}}">

  <!-- multi-case selection: checkboxes named case_ids (backend accepts arrays) -->
  <section class="card-elevated card-pad mb-4">
    <h2 class="card-title">{{.L.T "stat_cases"}} — {{.L.T "select_cases_hint"}}</h2>
    {{if not .Cases}}<p class="muted text-sm">{{.L.T "no_cases_yet"}}</p>{{end}}
    <div class="flex flex-wrap gap-2">
      {{range .Cases}}
      <label class="chip"><input type="checkbox" name="case_ids" value="{{.ID}}"{{if and $.PreselectCase (eq $.PreselectCase .ID)}} checked{{end}}> {{.Title}}</label>
      {{end}}
    </div>
  </section>

  <!-- query source: existing face OR probe image -->
  <section class="card-elevated card-pad mb-4">
    <h2 class="card-title">{{.L.T "query_source"}}</h2>
    <div class="flex gap-6 text-sm font-medium mb-3">
      <label class="flex items-center gap-2"><input type="radio" name="source" value="existing"{{if .PreselectFace}} checked{{end}}> {{.L.T "existing_face"}}</label>
      <label class="flex items-center gap-2"><input type="radio" name="source" value="probe"{{if not .PreselectFace}} checked{{end}}> {{.L.T "probe_image"}}</label>
    </div>
    <div id="existing-box">
      <select name="face_case" id="picker-case" class="form-input !mb-3 max-w-sm">
        <option value="">{{.L.T "pick_case"}}</option>
        {{range .Cases}}<option value="{{.ID}}"{{if eq $.PreselectCase .ID}} selected{{end}}>{{.Title}}</option>{{end}}
      </select>
      <div id="picker-faces" class="grid grid-cols-3 sm:grid-cols-6 gap-2"></div>
    </div>
    <input type="hidden" name="query_face_id" id="picked-face">
    <div id="probe-box">
      <label class="btn btn-outlined cursor-pointer inline-flex">
        {{.L.T "probe_image"}}
        <input type="file" name="probe" accept=".jpg,.jpeg,.png,.webp,.bmp" class="hidden">
      </label>
    </div>
  </section>

  <section class="flex items-center gap-4">
    <label class="text-sm font-medium">{{.L.T "top_k_label"}}
      <input type="number" name="top_k" value="100" min="1" max="1000" class="form-input !mb-0 w-24 inline-block ml-2">
    </label>
    <button class="btn btn-filled btn-lg">{{.L.T "run_search"}}</button>
  </section>
</form>
{{template "pagefoot" .}}
{{end}}
```

Also update the picker-item styling in `app.js` (the JS builds `.picker-item` divs): find
`d.className = "picker-item";` and change to:
```js
      d.className = "relative rounded-eds overflow-hidden border cursor-pointer transition hover:shadow-eds-hover";
      d.style.borderColor = "rgb(var(--c-outline-variant))";
```
and the selected-state line `d.classList.add("selected");` → additionally set
`d.style.outline = "2px solid rgb(var(--c-primary))"` (keep the class too).

Verify: `go test ./... 2>&1 | tail -3` → ok. Commit: `git commit -am "ui: search page restyle (multi-case chips, source switch)"`

---

### Task 12 — Search results restyle (sorted matches + cutoff + downloads) (6 min)

Rewrite `web/templates/search_results.html`. Keep every id/class from the JS contract
(`#cutoff`, `#cutoff-val`, `#dl-score`, `.hit-card[data-score]`, `[data-tagface]`). Layout:

```html
{{define "search_results"}}
{{template "head" .}}
<div class="page-head"><h1 class="page-title">{{.L.T "results_title"}}</h1></div>
<p class="muted text-sm -mt-4 mb-6">{{.L.TArgs "hits_count" "n" (printf "%d" .Run.HitCount)}}</p>

<section class="card-elevated card-pad mb-4">
  <h2 class="card-title">{{.L.T "compared_face"}}</h2>
  {{if .QueryURL}}
  <div class="relative inline-block max-w-[160px]"><img src="{{.QueryURL}}" alt="query face" class="w-full rounded-eds"
       data-bboxes='{{if .HasQBox}}[[{{index .QueryBBox 0}}, {{index .QueryBBox 1}}, {{index .QueryBBox 2}}, {{index .QueryBBox 3}}]]{{end}}'></div>
  {{else}}<p class="muted text-sm">{{.L.T "no_results"}}</p>{{end}}
</section>

<!-- cutoff: user-set score threshold to remove false positives from downloads -->
<section class="card-elevated card-pad mb-6">
  <label for="cutoff" class="text-sm font-medium">{{.L.T "cutoff_label"}}: <strong id="cutoff-val">{{printf "%.2f" .Run.Threshold}}</strong></label>
  <input type="range" id="cutoff" min="0" max="1" step="0.01" value="{{printf "%.2f" .Run.Threshold}}" class="w-full mt-2 accent-[rgb(var(--c-primary))]">
  <div class="flex gap-3 mt-4 flex-wrap">
    <a id="dl-score" href="/searches/{{.Run.ID}}/download?mode=score&min_score={{printf "%.2f" .Run.Threshold}}" class="btn btn-filled">{{.L.T "download_above_cutoff"}}</a>
    <a href="/searches/{{.Run.ID}}/download?mode=tagged" class="btn btn-outlined">{{.L.T "download_tagged_hits"}}</a>
  </div>
</section>

{{if not .Hits}}<div class="card-outlined card-pad text-center muted py-8">{{.L.T "no_results"}}</div>{{end}}

<!-- hits are already sorted best-score-first by the backend -->
<div class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-4">
  {{range .Hits}}
  <figure class="hit-card card-elevated overflow-hidden transition-opacity" data-score="{{printf "%.4f" .Score}}">
    <div class="relative bg-surface-high"><img src="{{.URL}}" alt="{{.Filename}}" loading="lazy" class="w-full h-auto block"
         data-bboxes='[[{{.BBoxX}}, {{.BBoxY}}, {{.BBoxW}}, {{.BBoxH}}]]'></div>
    <figcaption class="p-3">
      <span class="text-lg font-bold tabular-nums">{{printf "%.3f" .Score}}</span>
      <span class="muted text-xs ml-2">{{.CaseTitle}}</span><br>
      <span class="muted text-xs truncate block" title="{{.Filename}}">{{.Filename}}</span>
    </figcaption>
    <div class="hit-actions px-3 pb-3">
      <button class="btn btn-sm {{if .Tagged}}btn-outlined{{else}}btn-tonal{{end}}" data-tagface="{{.FaceID}}" data-on="{{if .Tagged}}1{{else}}0{{end}}">
        {{if .Tagged}}{{$.L.T "tagged_by_you"}}{{else}}{{$.L.T "tag_face"}}{{end}}</button>
    </div>
  </figure>
  {{end}}
</div>
{{template "pagefoot" .}}
{{end}}
```

The `.dimmed` class toggled by app.js needs styling — append to `eds.css` inside `@layer components`:
```css
  .hit-card.dimmed { opacity: 0.35; }
```
then rebuild CSS (`npm run build:css`) and commit the rebuilt file too.

Verify: `go test ./... 2>&1 | tail -3` → ok. Commit: `git commit -am "ui: results restyle + dimmed below-cutoff hits"`

---

### Task 13 — Login / register restyle (4 min)

Both pages are simple centered forms with NO csrf inputs and no language switcher (verified in
the current templates — do not add either). Rewrite each as a single elevated card, max-w-sm
centered. Replace `web/templates/login.html` entirely:

```html
{{define "login"}}
{{template "head" .}}
<div class="max-w-sm mx-auto mt-10">
  <div class="card-elevated card-pad">
    <h1 class="text-2xl font-bold">{{.L.T "login_title"}}</h1>
    <p class="muted text-sm mt-1 mb-4">{{.L.T "login_subtitle"}}</p>
    {{if .Err}}<div class="banner-error">{{.L.P "err" .Err}}</div>{{end}}
    <form method="post" action="/login">
      <label class="form-field"><span class="form-label">{{.L.T "username_label"}}</span>
        <input type="text" name="username" pattern="[0-9]{6}" maxlength="6" inputmode="numeric" autocomplete="username" required value="{{.FlashUser}}" autofocus class="form-input">
      </label>
      <label class="form-field"><span class="form-label">{{.L.T "password_label"}}</span>
        <input type="password" name="password" autocomplete="current-password" required class="form-input">
      </label>
      <button class="btn btn-filled w-full">{{.L.T "login_submit"}}</button>
    </form>
    <p class="muted text-sm text-center mt-4"><a href="/register" style="color:rgb(var(--c-primary))">{{.L.T "register"}} →</a></p>
  </div>
</div>
{{template "pagefoot" .}}
{{end}}
```

Replace `web/templates/register.html` entirely (note the extra fields and hint — keep all of them):

```html
{{define "register"}}
{{template "head" .}}
<div class="max-w-sm mx-auto mt-10">
  <div class="card-elevated card-pad">
    <h1 class="text-2xl font-bold">{{.L.T "reg_title"}}</h1>
    {{if .Err}}<div class="banner-error">{{.L.P "err" .Err}}</div>{{end}}
    <form method="post" action="/register">
      <label class="form-field"><span class="form-label">{{.L.T "username_label"}}</span>
        <input type="text" name="username" pattern="[0-9]{6}" maxlength="6" inputmode="numeric" autocomplete="off" required value="{{.FlashUser}}" autofocus class="form-input">
        <small class="muted text-xs">{{.L.T "reg_username_hint"}}</small>
      </label>
      <label class="form-field"><span class="form-label">{{.L.T "display_name_label"}}</span>
        <input type="text" name="display_name" maxlength="60" class="form-input">
      </label>
      <label class="form-field"><span class="form-label">{{.L.T "password_label"}}</span>
        <input type="password" name="password" minlength="8" autocomplete="new-password" required class="form-input">
      </label>
      <label class="form-field"><span class="form-label">{{.L.T "password2_label"}}</span>
        <input type="password" name="password2" minlength="8" autocomplete="new-password" required class="form-input">
      </label>
      <button class="btn btn-filled w-full">{{.L.T "reg_submit"}}</button>
    </form>
    <p class="muted text-sm text-center mt-4"><a href="/login" style="color:rgb(var(--c-primary))">← {{.L.T "login"}}</a></p>
  </div>
</div>
{{template "pagefoot" .}}
{{end}}
```

Verify: `go test -run TestRegisterLoginSession ./... 2>&1 | tail -3` → PASS. Commit:
`git commit -am "ui: login/register restyle"`

---

### Task 14 — Profile / admin / docs restyle (6 min)

- `profile.html`: card sections for password change + API tokens; token rows as `.table-eds`;
  keep `#copytok[data-tok]` button, all form names (`current_password`, `new_password`,
  `confirm_password`, `token_name`, `expires_days`, `token_id`) and csrf inputs.
- `admin.html`: stats row as four stat cards (reuse dashboard card markup), users table as
  `.table-eds` with role buttons, audit log as a second table; keep all form names/actions
  (`/admin/users`, `/admin/users/delete`, `/admin/users/role`).
- `docs.html`: wrap existing content in one `.card-elevated card-pad`; style `<h2>/<h3>` with
  `class="text-xl font-bold mt-6 mb-2"` / `class="text-base font-semibold mt-4 mb-1"`,
  method badges (`<span class="m">`) as inline pills: add to eds.css
  `.docs-method { @apply inline-block rounded-md px-2 py-0.5 text-xs font-bold mr-2; background: rgb(var(--c-primary-container)); color: rgb(var(--c-on-primary-container)); }`
  and use `class="docs-method"` on those spans (replace the old `m` class usage in docs.html).
  Add one new section at the end documenting `GET /api/v1/my-stats`:
  ```html
  <h3><span class="docs-method">GET</span> /api/v1/my-stats</h3>
  <p>User-level statistics over all cases the user can access.</p>
  <pre><code>{ "cases": 4, "images": 87, "images_with_faces": 61, "faces": 214 }</code></pre>
  ```

Rebuild CSS after eds.css change. Verify: `go test ./... 2>&1 | tail -3` → ok. Commit:
`git commit -am "ui: profile/admin/docs restyle + my-stats docs"`

---

### Task 15 — How-it-works page (full content) (8 min)

Replace the stub `web/templates/how_it_works.html` with this COMPLETE file (English by design,
same convention as docs.html). Copy verbatim:

```html
{{define "how_it_works"}}
{{template "head" .}}
<div class="page-head"><h1 class="page-title">{{.L.T "howitworks_title"}}</h1></div>

<section class="card-elevated card-pad mb-4">
  <h2 class="text-xl font-bold mt-0">What this app does — and what it never decides</h2>
  <p class="text-sm leading-relaxed mt-2">FaceSearch detects faces in your uploaded images (InsightFace SCRFD detector),
  aligns each face to a canonical pose using the five facial landmarks, and converts it into a
  512-dimensional embedding with an ArcFace model trained on ~2.6M labelled faces (buffalo_l).
  Searching compares embeddings by cosine similarity: <strong>the higher the score, the more
  similar two face images are</strong>. Scores range from 0 to 1; in practice different people
  usually score below ~0.4 and the same person above ~0.5, but there is no universal cutoff.</p>
  <div class="banner-error !my-3 font-medium">This application only <em>suggests</em> the best-matching faces.
  It does not identify anyone. The final decision — whether a match is significant, and what it means —
  is always upon you, the user, who knows the context of the case.</div>
</section>

<section class="card-elevated card-pad mb-4">
  <h2 class="text-xl font-bold mt-0">Why scores can be lower than expected</h2>
  <ul class="text-sm leading-relaxed list-disc pl-5 space-y-1 mt-2">
    <li><strong>Head angle and pose.</strong> The alignment step corrects small rotations, but a strong yaw (profile view), pitch (looking up/down) or roll changes which facial surfaces are visible. Two photos of the same person taken at very different angles can score noticeably lower than two frontal photos.</li>
    <li><strong>Age.</strong> Faces change with age progression and regression: soft-tissue volume, skin elasticity and feature proportions all shift over years. A photo from 10–20 years earlier will typically score lower than one from the same year.</li>
    <li><strong>Significant loss or increase of body fat.</strong> Facial adipose tissue is among the most visible soft-tissue change: major weight gain fills the midface and jawline, major weight loss deepens the orbital and cheek hollows. Both alter the overall face shape that embeddings capture, lowering scores even when identity is unchanged.</li>
    <li><strong>Other factors:</strong> facial hair, glasses, expression (smile vs neutral), lighting, image resolution and compression artifacts all reduce similarity scores.</li>
  </ul>
</section>

<section class="card-elevated card-pad mb-4">
  <h2 class="text-xl font-bold mt-0">Reviewing significant matches — a forensic-anthropological approach</h2>
  <p class="text-sm leading-relaxed mt-2">When the app surfaces a high-scoring candidate, treat it as a lead to verify, not a conclusion.
  Compare the two images side by side and focus on <strong>stable anatomical landmarks and their proportional
  relationships</strong>, because absolute pixel measurements are meaningless across different cameras, distances and resolutions:</p>
  <ol class="text-sm leading-relaxed list-decimal pl-5 space-y-2 mt-3">
    <li><strong>Orbitals and brow.</strong> Compare the shape of the eye sockets (round vs almond), the distance between the inner corners of the eyes relative to the width of one eye, and the prominence/angle of the brow ridge. The orbital structure is bony and stable across a lifetime.</li>
    <li><strong>Nose.</strong> Examine the nasal bridge height, the position and shape of the nose tip relative to the inner canthi, and the width of the alae (nostril wings) compared with the intercanthal distance. The nose is one of the most identity-stable features.</li>
    <li><strong>Midface proportions.</strong> Compare the vertical thirds: hairline→brow, brow→base of nose, base of nose→chin tip. Disproportion in any third (e.g. a notably longer or shorter lower third) is strong counter-evidence even when individual features look similar.</li>
    <li><strong>Jaw and chin.</strong> Compare the mandibular angle (square vs narrow), the gonial notch, jawline contour, and chin morphology (pointed, rounded, cleft). Bony jaw structure is stable; soft-tissue fullness around it is not — discount changes consistent with weight gain/loss or ageing.</li>
    <li><strong>Ears.</strong> Ear shape, helix attachment (attached vs prominent) and the tragus are highly individual and rarely change. Often visible only in profile shots.</li>
    <li><strong>Unique markers.</strong> Scars, moles, birthmarks, distinctive freckle patterns, or asymmetries (one eyebrow higher, facial asymmetry) carry high weight when present in both images at the same relative position.</li>
  </ol>
  <p class="text-sm leading-relaxed mt-3">Practical workflow: open several photos of each candidate person to establish their own baseline variation (pose, expression, age range), then check whether the match is consistent across <em>multiple independent landmarks</em>. A single similar feature is common between unrelated people; agreement across orbitals + nose + jaw proportions + at least one unique marker is what makes a match significant. Document which landmarks you compared and why before drawing any conclusion.</p>
</section>

<section class="card-filled card-pad">
  <h2 class="text-lg font-bold mt-0">Disclaimer</h2>
  <p class="text-sm leading-relaxed mt-2">FaceSearch is an investigative aid for reviewing your own image collections. Its output is a ranked list of similarity candidates, not an identification.
  Determining identity from facial imagery in any official or legal context requires examination by qualified forensic professionals under the applicable standards and chain-of-custody rules. Always apply professional judgment — the final word is yours.</p>
</section>
{{template "pagefoot" .}}
{{end}}
```

Add i18n key to `web/i18n/en.json`: `"howitworks_title": "How face recognition works — and how to use this app responsibly"`.

Verify: `go test -run TestHowItWorksPage ./... 2>&1 | tail -3` → PASS. Commit:
`git commit -am "ui: how-it-works page with forensic comparison guidance"`

---

### Task 16 — Cleanup + final gate (5 min)

```bash
rm web/static/app.css
gofmt -l .                 # expected: no output
go vet ./...               # expected: no output
go test ./...              # expected: ok facesearch  (~40-90s, all tests incl. new ones)
grep -rn 'src="http\|href="http' web/templates/ || echo "offline OK"   # expected: offline OK
```

If `go test` shows the SKIP line instead of PASS lines, the Postgres/Python deps are down —
restore them (previous plan Tasks 1–2) and re-run; do not accept a skip as green.

Final commit if anything changed:
```bash
git add -A && git commit -m "chore: drop legacy app.css; full suite green, offline UI verified" || echo clean
```

## Tests / validation summary

| # | What's proven | How (exact command) | Red expected? |
|---|---------------|---------------------|---------------|
| 1 | Harness + deps up, sharing bug fixed | `go test -run 'TestBootSmoke\|TestShareCaseWithUser' ./...` → ok | no (fix env if SKIP) |
| 2 | processed_count + /case/:id/status JSON (images=2, processed=2, faces=6; API JSON has field) | `go test -run TestCaseProgressStatus ./...` | YES until Task 2 step 2 |
| 3 | my-stats endpoint values + dashboard stat cards render them | `go test -run TestMyStats ./...` | YES until implemented |
| 4 | /how-it-works serves required content (final decision / forensic / body fat) | `go test -run TestHowItWorksPage ./...` | YES until route+stub |
| 5–6 | Tailwind build produces committed offline CSS with tokens + components | `npm run build:css && grep -c progress-bar web/static/css/tailwind.css` ≥1 | no (build error if config wrong) |
| 7 | New layout renders; theme switch present; zero external URLs | `go test -run TestBootSmoke ./...` + offline grep | no |
| 8–15 | All pages render through the real router with new markup (existing feature tests keep passing: upload E2E, search, delete cascade, admin, bearer auth) | `go test ./...` → ok | only if a template breaks rendering |

TDD discipline: Tasks 2–4 follow red→green per task; frontend tasks are verified by the same
suite (templates render through the real router in the harness) plus the build/grep gates. Never
weaken an assertion to pass — fix markup or code instead.

## Risks, tradeoffs, and open questions

1. **Tailwind version drift.** The plan pins `tailwindcss@^3.4` deliberately; installing v4
   (CSS-first config) breaks every command here. If `npm install` picks a different major, stop
   and pin explicitly in package.json before building.
2. **Dark palette is partially derived.** The spec ships dark anchors for primary/surface/
   on-surface only ("dark theming in progress"). Task 6's `.dark` values are M3-consistent
   derivations — visually verify both themes once (toggle button) and adjust the triplet values
   in `theme.css` if a contrast pair looks off; no template changes needed.
3. **Orto RNIDS font unavailable offline.** The spec mandates it but it is custom-licensed; the
   plan uses its declared fallback stack (`system-ui/Roboto/Arial`). If the user later supplies
   the font files, drop them in `web/static/fonts/` and add an `@font-face` to theme.css.
4. **Progress polling interval.** 2 s on case detail (user is actively waiting) and 5 s
   dashboard auto-reload are the "reasonable intervals" chosen; both live in one place each
   (`app.js`) if tuning is wanted. The status endpoint is cheap (one indexed row + count).
5. **i18n coverage.** New strings exist only in `en.json`; other languages fall back to English
   per the existing `T()` behavior. Translating 37 files for ~8 new keys is out of scope — flag
   it if the user wants it.
6. **Existing dev data.** The shared DB still contains pre-fix rows (2 users/2 cases/6 images,
   faces=0). Tests create unique users and clean up; nothing here migrates old data. If you want
   the 6 stuck images re-processed, start the real server once — `RecoverStuckCases` handles it.
7. **Out of scope by design:** per-face exclusion persistence (the cutoff slider already covers
   "remove false positives" at download time), dark-mode Figma gaps noted in the spec, CSRF
   hardening (explicitly deferred project-wide), CI setup.
