package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// ---------- search form ----------

func SearchPage(c *gin.Context) {
	u := currentUser(c)
	cases, _ := listAccessibleCases(u.ID)
	preselectFace := c.Query("face_id")
	var preselectCase string
	if preselectFace != "" {
		db.Pool.QueryRow(`SELECT i.case_id FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, preselectFace).Scan(&preselectCase)
	} else if cid := c.Query("case_id"); cid != "" {
		for _, cs := range cases { // only accept a case the user can actually access
			if cs.ID == cid {
				preselectCase = cid
				break
			}
		}
	}
	renderPage(c, 200, "search", gin.H{
		"Cases":         cases,
		"PreselectFace": preselectFace,
		"PreselectCase": preselectCase,
		"Err":           c.Query("err"),
	})
}

// searchErrKey maps createSearchRun errors to stable i18n codes.
func searchErrKey(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "no cases selected"):
		return "serr_no_cases_selected"
	case strings.Contains(s, "no access"):
		return "serr_no_access"
	case strings.Contains(s, "query face not found"):
		return "serr_query_face_not_found"
	case strings.Contains(s, "probe image type not supported"):
		return "serr_probe_failed"
	case strings.Contains(s, "probe processing failed"):
		return "serr_probe_failed"
	case strings.Contains(s, "no face found in probe"):
		return "serr_no_face_in_probe"
	default:
		return "serr_no_query"
	}
}

// facesForPicker returns faces of a case for the query-face picker (JS).
func FacesPickerHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Query("case_id")
	if !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	rows, err := db.Pool.Query(`SELECT f.id, i.id, i.filename, i.width, i.height, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, f.det_score
		FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1 ORDER BY f.det_score DESC LIMIT 200`, caseID)
	if err != nil {
		c.JSON(500, gin.H{"error": "db"})
		return
	}
	defer rows.Close()
	type faceOut struct {
		ID    string  `json:"id"`
		Img   string  `json:"img"`
		File  string  `json:"file"`
		W     int     `json:"w"`
		H     int     `json:"h"`
		BBoxX int     `json:"bx"`
		BBoxY int     `json:"by"`
		BBoxW int     `json:"bw"`
		BBoxH int     `json:"bh"`
		Score float64 `json:"score"`
	}
	out := []faceOut{}
	for rows.Next() {
		var f faceOut
		rows.Scan(&f.ID, &f.Img, &f.File, &f.W, &f.H, &f.BBoxX, &f.BBoxY, &f.BBoxW, &f.BBoxH, &f.Score)
		out = append(out, f)
	}
	c.JSON(200, out)
}

// ---------- run creation (shared by web + API) ----------

type searchQuery struct {
	CaseIDs     []string
	QueryFaceID string // face:<uuid> from an existing case
	ProbeBytes  []byte // or a new probe image
	ProbeName   string
	TopK        int
}

// createSearchRun validates access, resolves the query embedding and stores run+hits.
func (s *searchQuery) createSearchRun(userID int64) (string, error) {
	if len(s.CaseIDs) == 0 {
		return "", fmt.Errorf("no cases selected")
	}
	for _, cid := range s.CaseIDs {
		if !isUUID(cid) || !canAccessCase(userID, cid) {
			return "", fmt.Errorf("no access to case %s", shortID(cid))
		}
	}
	if s.TopK <= 0 || s.TopK > 1000 {
		s.TopK = 100
	}

	var (
		queryEmb []float32
		source   string
	)
	switch {
	case s.QueryFaceID != "":
		var embText string
		err := db.Pool.QueryRow(`SELECT embedding::text FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, s.QueryFaceID).Scan(&embText)
		if err != nil {
			return "", fmt.Errorf("query face not found")
		}
		queryEmb, _ = parseVecText(embText)
		source = "face:" + s.QueryFaceID
	case len(s.ProbeBytes) > 0:
		ext := strings.ToLower(filepath.Ext(sanitizeFilename(s.ProbeName)))
		if !isAllowedImage("x" + ext) {
			ext = ".jpg"
		}
		if !validateImageMagic(ext, s.ProbeBytes) {
			// Try common image signatures; reject unknown content to avoid storing/serving active content.
			switch {
			case len(s.ProbeBytes) >= 3 && s.ProbeBytes[0] == 0xFF && s.ProbeBytes[1] == 0xD8 && s.ProbeBytes[2] == 0xFF:
				ext = ".jpg"
			case len(s.ProbeBytes) >= 8 && bytes.Equal(s.ProbeBytes[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
				ext = ".png"
			case len(s.ProbeBytes) >= 12 && string(s.ProbeBytes[0:4]) == "RIFF" && string(s.ProbeBytes[8:12]) == "WEBP":
				ext = ".webp"
			case len(s.ProbeBytes) >= 2 && s.ProbeBytes[0] == 'B' && s.ProbeBytes[1] == 'M':
				ext = ".bmp"
			default:
				return "", fmt.Errorf("probe image type not supported")
			}
		}
		out, err := workers.callPython(s.ProbeBytes)
		if err != nil {
			return "", fmt.Errorf("probe processing failed: %w", err)
		}
		if len(out.Faces) == 0 {
			return "", fmt.Errorf("no face found in probe image")
		}
		best := out.Faces[0]
		for _, f := range out.Faces[1:] {
			if f.Score > best.Score {
				best = f
			}
		}
		queryEmb = best.Embedding
		stored := randomHex(16) + ext
		os.MkdirAll(filepath.Join(cfg.DataDir, "probes"), 0o750)
		if err := os.WriteFile(filepath.Join(cfg.DataDir, "probes", stored), s.ProbeBytes, 0o640); err != nil {
			return "", err
		}
		var pid string
		err = db.Pool.QueryRow(`INSERT INTO probe_images (user_id, stored_name, width, height) VALUES ($1,$2,$3,$4) RETURNING id`,
			userID, stored, out.Width, out.Height).Scan(&pid)
		if err != nil {
			return "", err
		}
		source = "probe:" + pid
	default:
		return "", fmt.Errorf("no query face or probe provided")
	}

	runID := randomUUID()
	tx, err := db.Pool.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO search_runs (id, user_id, query_source, query_embedding, case_ids, top_k)
		VALUES ($1,$2,$3,$4::vector,$5,$6)`, runID, userID, source, vecLiteral(queryEmb), s.CaseIDs, s.TopK)
	if err != nil {
		return "", err
	}

	rows, err := tx.Query(`SELECT f.id FROM faces f JOIN images i ON i.id=f.image_id
		WHERE i.case_id = ANY($1::uuid[]) AND 1 - (f.embedding <=> $2::vector) >= 0.05
		ORDER BY f.embedding <=> $2 ASC LIMIT $3`, s.CaseIDs, vecLiteral(queryEmb), s.TopK)
	if err != nil {
		return "", err
	}
	var hitIDs []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		hitIDs = append(hitIDs, id)
	}
	rows.Close()

	scoreRows, err := tx.Query(`SELECT f.id, 1 - (f.embedding <=> $1::vector) FROM faces f WHERE f.id = ANY($2::uuid[])`, vecLiteral(queryEmb), hitIDs)
	if err != nil {
		return "", err
	}
	scores := map[string]float64{}
	for scoreRows.Next() {
		var id string
		var sc float64
		scoreRows.Scan(&id, &sc)
		scores[id] = sc
	}
	scoreRows.Close()

	for _, hid := range hitIDs {
		tx.Exec(`INSERT INTO search_hits (run_id, face_id, score) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, runID, hid, scores[hid])
	}
	tx.Exec(`UPDATE search_runs SET hit_count=$2 WHERE id=$1`, runID, len(hitIDs))
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return runID, nil
}

func randomUUID() string { return uuid.NewString() }

func isUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

func shortID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

// ---------- web handlers ----------

func CreateSearchHandler(c *gin.Context) {
	u := currentUser(c)
	var caseIDs []string
	for _, v := range c.PostFormArray("case_ids") {
		if v != "" {
			caseIDs = append(caseIDs, v)
		}
	}
	q := &searchQuery{CaseIDs: caseIDs, QueryFaceID: strings.TrimSpace(c.PostForm("query_face_id")), TopK: parseTopK(c.PostForm("top_k"), 100)}

	file, hdr, err := c.Request.FormFile("probe")
	if err == nil {
		defer file.Close()
		raw, rerr := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
		if rerr != nil || int64(len(raw)) > maxFileBytes {
			c.Redirect(http.StatusFound, "/search?err=probe_too_large")
			return
		}
		q.ProbeBytes = raw
		q.ProbeName = sanitizeFilename(hdr.Filename)
	}

	runID, err := q.createSearchRun(u.ID)
	if err != nil {
		log.Printf("search run failed: %v", err)
		c.Redirect(http.StatusFound, "/search?err="+searchErrKey(err))
		return
	}
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "search_run", runID, c.ClientIP())
	c.Redirect(http.StatusFound, "/searches/"+runID)
}

type hitRow struct {
	FaceID    string
	ImageID   string
	Filename  string
	CaseTitle string
	BBoxX     int
	BBoxY     int
	BBoxW     int
	BBoxH     int
	Score     float64
	Tagged    bool
	URL       string
}

func SearchResultsPage(c *gin.Context) {
	u := currentUser(c)
	runID := c.Param("id")
	var (
		userID    int64
		source    string
		threshold float64
		hitCount  int
		createdAt time.Time
	)
	err := db.Pool.QueryRow(`SELECT user_id, query_source, threshold, hit_count, created_at FROM search_runs WHERE id=$1`, runID).
		Scan(&userID, &source, &threshold, &hitCount, &createdAt)
	if err != nil || userID != u.ID {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}

	// query image reference (the compared face must be visible on the site)
	queryURL := ""
	var qBBox [4]int
	hasQBox := false
	if strings.HasPrefix(source, "face:") {
		fid := strings.TrimPrefix(source, "face:")
		var imgID string
		db.Pool.QueryRow(`SELECT i.id, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, fid).
			Scan(&imgID, &qBBox[0], &qBBox[1], &qBBox[2], &qBBox[3])
		if imgID != "" {
			queryURL = "/img/" + imgID
			hasQBox = true
		}
	} else if strings.HasPrefix(source, "probe:") {
		pid := strings.TrimPrefix(source, "probe:")
		var stored string
		if db.Pool.QueryRow(`SELECT stored_name FROM probe_images WHERE id=$1`, pid).Scan(&stored) == nil {
			queryURL = "/probe/" + pid
		}
	}

	rows, err := db.Pool.Query(`
		SELECT h.face_id, i.id, i.filename, c.title, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, h.score,
		       EXISTS(SELECT 1 FROM face_tags t WHERE t.face_id=h.face_id AND t.user_id=$2)
		FROM search_hits h
		JOIN faces f ON f.id = h.face_id
		JOIN images i ON i.id = f.image_id
		JOIN cases c ON c.id = i.case_id
		WHERE h.run_id = $1
		ORDER BY h.score DESC`, runID, u.ID)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	defer rows.Close()
	hits := []hitRow{}
	for rows.Next() {
		var h hitRow
		rows.Scan(&h.FaceID, &h.ImageID, &h.Filename, &h.CaseTitle, &h.BBoxX, &h.BBoxY, &h.BBoxW, &h.BBoxH, &h.Score, &h.Tagged)
		h.URL = "/img/" + h.ImageID
		hits = append(hits, h)
	}

	renderPage(c, 200, "search_results", gin.H{
		"Run":       gin.H{"ID": runID, "Source": source, "Threshold": threshold, "HitCount": hitCount, "CreatedAt": createdAt},
		"Hits":      hits,
		"QueryURL":  queryURL,
		"QueryBBox": qBBox,
		"HasQBox":   hasQBox,
	})
}

// ---------- tagging ----------

func safeLocalRedirect(c *gin.Context, fallback string) {
	ref := c.GetHeader("Referer")
	if ref == "" {
		c.Redirect(http.StatusFound, fallback)
		return
	}
	u, err := url.Parse(ref)
	if err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		c.Redirect(http.StatusFound, fallback)
		return
	}
	dest := u.Path
	if u.RawQuery != "" {
		dest += "?" + u.RawQuery
	}
	c.Redirect(http.StatusFound, dest)
}

func TagFaceHandler(c *gin.Context) {
	u := currentUser(c)
	faceID := c.Param("id")
	note := strings.TrimSpace(c.PostForm("note"))
	var caseID string
	err := db.Pool.QueryRow(`SELECT i.case_id FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, faceID).Scan(&caseID)
	if err != nil || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	db.Pool.Exec(`INSERT INTO face_tags (face_id, user_id, note) VALUES ($1,$2,$3) ON CONFLICT (face_id,user_id) DO UPDATE SET note=EXCLUDED.note`, faceID, u.ID, note)
	if isJSONRequest(c) {
		c.JSON(200, gin.H{"tagged": true})
		return
	}
	safeLocalRedirect(c, "/case/"+caseID)
}

func UntagFaceHandler(c *gin.Context) {
	u := currentUser(c)
	faceID := c.Param("id")
	var caseID string
	err := db.Pool.QueryRow(`SELECT i.case_id FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, faceID).Scan(&caseID)
	if err != nil || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	db.Pool.Exec(`DELETE FROM face_tags WHERE face_id=$1 AND user_id=$2`, faceID, u.ID)
	if isJSONRequest(c) {
		c.JSON(200, gin.H{"tagged": false})
		return
	}
	safeLocalRedirect(c, "/case/"+caseID)
}

func isJSONRequest(c *gin.Context) bool {
	return strings.HasPrefix(c.GetHeader("Accept"), "application/json") || c.GetHeader("X-Requested-With") == "fetch"
}

// parseTopK helper for API
func parseTopK(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 1000 {
		return def
	}
	return n
}
