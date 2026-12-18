package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// downloadZip streams a zip of case images matching the requested filter.
// mode=tagged  -> images containing faces tagged by the current user (in run's cases)
// mode=score   -> images with at least one hit >= min_score from the run
func DownloadHandler(c *gin.Context) {
	u := currentUser(c)
	runID := c.Param("id")
	mode := c.DefaultQuery("mode", "tagged")
	isAPI := strings.HasPrefix(c.Request.URL.Path, "/api/")

	fail := func(code int, msg string) {
		if isAPI {
			c.AbortWithStatusJSON(code, gin.H{"error": msg})
		} else {
			c.AbortWithStatus(code)
		}
	}
	if !isUUID(runID) {
		fail(http.StatusNotFound, "run not found")
		return
	}

	var userID int64
	var caseIDs []string
	err := db.Pool.QueryRow(`SELECT user_id, case_ids FROM search_runs WHERE id=$1`, runID).Scan(&userID, &caseIDs)
	if err != nil || userID != u.ID {
		fail(http.StatusNotFound, "run not found")
		return
	}

	type entry struct {
		ImageID   string  `json:"image_id"`
		Filename  string  `json:"filename"`
		Stored    string  `json:"-"`
		CaseTitle string  `json:"case"`
		BestScore float64 `json:"best_score,omitempty"`
	}
	var entries []entry

	switch mode {
	case "score":
		minScore, _ := strconv.ParseFloat(c.DefaultQuery("min_score", "0"), 32)
		rows, err := db.Pool.Query(`SELECT i.id, i.filename, i.stored_name, c.title, max(h.score)
			FROM search_hits h JOIN faces f ON f.id=h.face_id JOIN images i ON i.id=f.image_id JOIN cases c ON c.id=i.case_id
			WHERE h.run_id=$1 AND h.score >= $2 GROUP BY i.id, i.filename, i.stored_name, c.title ORDER BY max(h.score) DESC`, runID, minScore)
		if err != nil {
			c.AbortWithStatus(500)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var e entry
			rows.Scan(&e.ImageID, &e.Filename, &e.Stored, &e.CaseTitle, &e.BestScore)
			entries = append(entries, e)
		}
	default: // tagged
		rows, err := db.Pool.Query(`SELECT DISTINCT i.id, i.filename, i.stored_name, c.title
			FROM images i JOIN cases c ON c.id=i.case_id
			WHERE i.case_id = ANY($1::uuid[]) AND EXISTS (
				SELECT 1 FROM faces f WHERE f.image_id=i.id AND EXISTS(
					SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$2))`, caseIDs, u.ID)
		if err != nil {
			c.AbortWithStatus(500)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var e entry
			rows.Scan(&e.ImageID, &e.Filename, &e.Stored, &e.CaseTitle)
			entries = append(entries, e)
		}
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="facesearch_%s_%s.zip"`, mode, shortID(runID)))
	zw := zip.NewWriter(c.Writer)
	defer zw.Close()

	manifest := map[string]any{"mode": mode, "run_id": runID, "files": []map[string]any{}}
	for _, e := range entries {
		p := filepath.Join(cfg.DataDir, "uploads", caseOfImage(e.ImageID), e.Stored)
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		w, err := zw.Create(sanitizeFilename(e.Filename))
		if err != nil {
			continue
		}
		w.Write(raw)
		mf := map[string]any{"filename": e.Filename, "case": e.CaseTitle, "image_id": e.ImageID}
		if mode == "score" {
			mf["best_score"] = round4(e.BestScore)
		}
		fl, _ := manifest["files"].([]map[string]any)
		manifest["files"] = append(fl, mf)
	}
	mw, _ := zw.Create("manifest.json")
	json.NewEncoder(mw).Encode(manifest)
}

func caseOfImage(imageID string) string {
	var cid string
	db.Pool.QueryRow(`SELECT case_id FROM images WHERE id=$1`, imageID).Scan(&cid)
	return cid
}

func round4(f float64) float64 { return float64(int64(f*10000)) / 10000 }
func CaseDownloadHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	rows, err := db.Pool.Query(`SELECT DISTINCT i.id, i.filename, i.stored_name
		FROM images i WHERE i.case_id=$1 AND EXISTS (
			SELECT 1 FROM faces f WHERE f.image_id=i.id AND EXISTS(
				SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$2))`, caseID, u.ID)
	if err != nil {
		c.AbortWithStatus(500)
		return
	}
	defer rows.Close()
	type entry struct{ ID, Filename, Stored string }
	var entries []entry
	for rows.Next() {
		var e entry
		rows.Scan(&e.ID, &e.Filename, &e.Stored)
		entries = append(entries, e)
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="facesearch_case_%s_tagged.zip"`, shortID(caseID)))
	zw := zip.NewWriter(c.Writer)
	defer zw.Close()
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "uploads", caseID, e.Stored))
		if err != nil {
			continue
		}
		w, _ := zw.Create(sanitizeFilename(e.Filename))
		w.Write(raw)
	}
}
