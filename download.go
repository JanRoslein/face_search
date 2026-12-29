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

	type fileEntry struct {
		ImageID   string  `json:"image_id"`
		CaseID    string  `json:"-"`
		Filename  string  `json:"filename"`
		Stored    string  `json:"-"`
		CaseTitle string  `json:"case"`
		BestScore float64 `json:"best_score,omitempty"`
	}

	var files []fileEntry
	fileIdx := map[string]int{}
	ensureFile := func(imageID, caseID, filename, stored, caseTitle string) int {
		if idx, ok := fileIdx[imageID]; ok {
			return idx
		}
		fileIdx[imageID] = len(files)
		files = append(files, fileEntry{ImageID: imageID, CaseID: caseID, Filename: filename, Stored: stored, CaseTitle: caseTitle})
		return fileIdx[imageID]
	}

	hits := []map[string]any{}

	switch mode {
	case "score":
		minScore, _ := strconv.ParseFloat(c.DefaultQuery("min_score", "0"), 32)
		rows, err := db.Pool.Query(`SELECT h.face_id, i.id, i.filename, i.stored_name, i.case_id, c.title,
			f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, h.score
			FROM search_hits h JOIN faces f ON f.id=h.face_id JOIN images i ON i.id=f.image_id JOIN cases c ON c.id=i.case_id
			WHERE h.run_id=$1 AND h.score >= $2 ORDER BY h.score DESC`, runID, minScore)
		if err != nil {
			c.AbortWithStatus(500)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var fid, imageID, filename, stored, caseID, caseTitle string
			var bx, by, bw, bh int
			var sc float64
			if err := rows.Scan(&fid, &imageID, &filename, &stored, &caseID, &caseTitle, &bx, &by, &bw, &bh, &sc); err != nil {
				continue
			}
			idx := ensureFile(imageID, caseID, filename, stored, caseTitle)
			if sc > files[idx].BestScore {
				files[idx].BestScore = sc
			}
			hits = append(hits, map[string]any{
				"face_id":  fid,
				"image_id": imageID,
				"filename": filename,
				"case":     caseTitle,
				"bbox":     [4]int{bx, by, bw, bh},
				"score":    round4(sc),
			})
		}
	default: // tagged
		rows, err := db.Pool.Query(`SELECT f.id, i.id, i.filename, i.stored_name, i.case_id, c.title,
			f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h
			FROM faces f
			JOIN images i ON i.id = f.image_id
			JOIN cases c ON c.id = i.case_id
			WHERE i.case_id = ANY($1::uuid[]) AND EXISTS (
				SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$2)
			ORDER BY c.title, i.filename, f.bbox_y, f.bbox_x`, caseIDs, u.ID)
		if err != nil {
			c.AbortWithStatus(500)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var fid, imageID, filename, stored, caseID, caseTitle string
			var bx, by, bw, bh int
			if err := rows.Scan(&fid, &imageID, &filename, &stored, &caseID, &caseTitle, &bx, &by, &bw, &bh); err != nil {
				continue
			}
			ensureFile(imageID, caseID, filename, stored, caseTitle)
			hits = append(hits, map[string]any{
				"face_id":  fid,
				"image_id": imageID,
				"filename": filename,
				"case":     caseTitle,
				"bbox":     [4]int{bx, by, bw, bh},
			})
		}
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="facesearch_%s_%s.zip"`, mode, shortID(runID)))
	zw := zip.NewWriter(c.Writer)
	defer zw.Close()

	manifest := map[string]any{"mode": mode, "run_id": runID, "files": []map[string]any{}, "hits": hits}
	for _, e := range files {
		p := filepath.Join(cfg.DataDir, "uploads", e.CaseID, e.Stored)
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

func round4(f float64) float64 { return float64(int64(f*10000)) / 10000 }
func CaseDownloadHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	rows, err := db.Pool.Query(`SELECT f.id, i.id, i.filename, i.stored_name, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h
		FROM faces f
		JOIN images i ON i.id = f.image_id
		WHERE i.case_id=$1 AND EXISTS (
			SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$2)
		ORDER BY i.filename, f.bbox_y, f.bbox_x`, caseID, u.ID)
	if err != nil {
		c.AbortWithStatus(500)
		return
	}
	defer rows.Close()
	type fileEntry struct{ ID, Filename, Stored string }
	var files []fileEntry
	fileIdx := map[string]int{}
	hits := []map[string]any{}
	for rows.Next() {
		var fid, imageID, filename, stored string
		var bx, by, bw, bh int
		if err := rows.Scan(&fid, &imageID, &filename, &stored, &bx, &by, &bw, &bh); err != nil {
			continue
		}
		if _, ok := fileIdx[imageID]; !ok {
			fileIdx[imageID] = len(files)
			files = append(files, fileEntry{ID: imageID, Filename: filename, Stored: stored})
		}
		hits = append(hits, map[string]any{
			"face_id":  fid,
			"image_id": imageID,
			"filename": filename,
			"bbox":     [4]int{bx, by, bw, bh},
		})
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="facesearch_case_%s_tagged.zip"`, shortID(caseID)))
	zw := zip.NewWriter(c.Writer)
	defer zw.Close()
	manifest := map[string]any{"case_id": caseID, "files": []map[string]any{}, "hits": hits}
	for _, e := range files {
		raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "uploads", caseID, e.Stored))
		if err != nil {
			continue
		}
		w, err := zw.Create(sanitizeFilename(e.Filename))
		if err != nil {
			continue
		}
		w.Write(raw)
		fl, _ := manifest["files"].([]map[string]any)
		manifest["files"] = append(fl, map[string]any{"filename": e.Filename, "image_id": e.ID})
	}
	mw, _ := zw.Create("manifest.json")
	json.NewEncoder(mw).Encode(manifest)
}
