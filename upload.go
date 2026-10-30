package main

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// ---------- limits (zip-bomb / abuse protection) ----------

const (
	maxFilesPerUpload  = 200
	maxFileBytes       = 15 << 20                       // 15 MB per image
	maxZipBytes        = 150 << 20                      // compressed zip cap
	maxZipUncompressed = 300 << 20                      // total extracted cap (zip-bomb guard)
	allowedImageExts   = " .jpg .jpeg .png .webp .bmp " // space-padded both ends for the " ext " lookup
)

func isAllowedImage(name string) bool {
	return strings.Contains(allowedImageExts, " "+strings.ToLower(filepath.Ext(name))+" ")
}

// sanitizeFilename strips any path components; only the base name survives.
func sanitizeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" {
		return "image.jpg"
	}
	return name
}

// ---------- python pipeline client ----------

type pyFace struct {
	BBox      [4]int      `json:"bbox"`
	Score     float64     `json:"score"`
	Landmarks [][]float64 `json:"landmarks"`
	Embedding []float32   `json:"embedding"`
}

type pyResponse struct {
	Width  int      `json:"width"`
	Height int      `json:"height"`
	Faces  []pyFace `json:"faces"`
}

var httpClient = &http.Client{Timeout: 180 * time.Second}

// callPython runs the full detect -> align -> ArcFace pipeline on one image.
func (w *WorkerPool) callPython(imageBytes []byte) (*pyResponse, error) {
	payload := map[string]any{"image_b64": base64.StdEncoding.EncodeToString(imageBytes), "det_score_thresh": 0.5}
	body, _ := json.Marshal(payload)
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequest("POST", w.pyURL+"/pipeline", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(500*(attempt+1)) * time.Millisecond)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			lastErr = fmt.Errorf("python service %d: %.300s", resp.StatusCode, raw)
			continue
		}
		var out pyResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("bad python response: %w", err)
		}
		return &out, nil
	}
	return nil, lastErr
}

// ---------- worker pool (goroutines) ----------

type job struct {
	caseID   string
	imageIDs []string
}

type WorkerPool struct {
	db    *DB
	pyURL string
	queue chan job
	wg    sync.WaitGroup
}

func NewWorkerPool(d *DB, pyURL string, n int) *WorkerPool {
	return &WorkerPool{db: d, pyURL: pyURL, queue: make(chan job, 4096)}
}

// Start launches the processing goroutines.
func (w *WorkerPool) Start() {
	for i := 0; i < cfg.Workers; i++ {
		w.wg.Add(1)
		go w.worker(i)
	}
	log.Printf("worker pool started: %d goroutines", cfg.Workers)
}

func (w *WorkerPool) worker(id int) {
	defer w.wg.Done()
	for j := range w.queue {
		w.processJob(j)
	}
}

// Enqueue schedules images for face extraction.
func (w *WorkerPool) Enqueue(caseID string, imageIDs []string) {
	if len(imageIDs) == 0 {
		return
	}
	select {
	case w.queue <- job{caseID: caseID, imageIDs: imageIDs}:
	default: // queue full — DB-driven recovery picks these up on next restart
		log.Printf("queue full; %d images of case %s deferred", len(imageIDs), caseID)
	}
}

func (w *WorkerPool) processJob(j job) {
	for _, imageID := range j.imageIDs {
		w.processImage(j.caseID, imageID)
	}
	w.finalizeCase(j.caseID)
}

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

// finalizeCase marks the case ready once every image has settled (done or failed).
func (w *WorkerPool) finalizeCase(caseID string) {
	var pending int
	w.db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1 AND status NOT IN ('done','failed')`, caseID).Scan(&pending)
	if pending == 0 {
		w.db.Pool.Exec(`UPDATE cases SET status='ready', updated_at=now() WHERE id=$1 AND status<>'error'`, caseID)
	}
}

// RecoverStuckCases re-queues images that were never processed (server restart).
func (w *WorkerPool) RecoverStuckCases() (int, error) {
	rows, err := w.db.Pool.Query(`SELECT id FROM cases WHERE status='processing'`)
	if err != nil {
		return 0, err
	}
	var caseIDs []string
	for rows.Next() {
		var id string
		rows.Scan(&id)
		caseIDs = append(caseIDs, id)
	}
	rows.Close()
	total := 0
	for _, cid := range caseIDs {
		irows, err := w.db.Pool.Query(`SELECT id FROM images WHERE case_id=$1 AND status='pending'`, cid)
		if err != nil {
			continue
		}
		var ids []string
		for irows.Next() {
			var id string
			irows.Scan(&id)
			ids = append(ids, id)
		}
		irows.Close()
		if len(ids) == 0 {
			settleCaseIfIdle(cid) // empty case that never got an upload
			continue
		}
		w.Enqueue(cid, ids)
		total += len(ids)
	}
	return total, nil
}

// ---------- upload ingestion (zip or folder of images) ----------

// canManageCase reports whether the user owns the case or is an admin.
func canManageCase(u User, caseID string) bool {
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil {
		return false
	}
	return owner == u.ID || u.Role == "admin"
}

// ingestMultipart parses the multipart body (form field "files": one .zip or
// many images), stores files, registers image rows and enqueues processing.
// Returns (acceptedCount, errKey); errKey is "" on success.
func ingestMultipart(c *gin.Context, caseID string) (int, string) {
	if ct := c.GetHeader("Content-Type"); !strings.HasPrefix(ct, "multipart/form-data") {
		return 0, "bad_upload"
	}
	// The CSRF middleware already parsed multipart bodies; this is a no-op
	// in that case and covers direct API-style calls.
	if err := c.Request.ParseMultipartForm(64 << 20); err != nil {
		return 0, "bad_upload"
	}

	dir := filepath.Join(cfg.DataDir, "uploads", caseID)
	os.MkdirAll(dir, 0o750)

	var newImageIDs []string
	added := 0
	errKey := ""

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
			n, zerr := ingestZipPart(rc, dir, caseID, &newImageIDs)
			rc.Close()
			if zerr != nil {
				log.Printf("zip ingest: %v", zerr)
				errKey = "zip"
				break
			}
			added += n
		default:
			if !isAllowedImage(name) || fh.Size > maxFileBytes {
				continue // skip disallowed or oversized files silently
			}
			src, err := fh.Open()
			if err != nil {
				errKey = "io"
				break
			}
			id := randomHex(16) + strings.ToLower(filepath.Ext(name))
			dst, err := os.Create(filepath.Join(dir, id))
			if err != nil {
				src.Close()
				errKey = "io"
				break
			}
			n, err := io.Copy(dst, io.LimitReader(src, maxFileBytes+1))
			dst.Close()
			src.Close()
			if err != nil || n > maxFileBytes {
				os.Remove(filepath.Join(dir, id))
				errKey = "size"
				break
			}
			var iid string
			if err := db.Pool.QueryRow(`INSERT INTO images (case_id, filename, stored_name, size_bytes) VALUES ($1,$2,$3,$4) RETURNING id`,
				caseID, name, id, n).Scan(&iid); err != nil {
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
	return added, errKey
}

// settleCaseIfIdle marks a processing case ready when nothing remains to be
// processed (covers failed/empty uploads that would otherwise leave the case
// stuck in "processing" forever).
func settleCaseIfIdle(caseID string) {
	var pending int
	db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1 AND status NOT IN ('done','failed')`, caseID).Scan(&pending)
	if pending == 0 {
		db.Pool.Exec(`UPDATE cases SET status='ready', updated_at=now() WHERE id=$1 AND status='processing'`, caseID)
	}
}

func UploadHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canManageCase(u, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	added, errKey := ingestMultipart(c, caseID)
	if added > 0 {
		db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "images_uploaded", fmt.Sprintf("%s:%d", caseID, added), c.ClientIP())
	}
	if errKey != "" {
		c.Redirect(http.StatusFound, "/case/"+caseID+"?up_err="+errKey)
		return
	}
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

// ingestZipPart buffers the zip part (capped) and extracts allowed images with
// per-entry and total size caps to defend against zip bombs.
func ingestZipPart(part io.Reader, dir, caseID string, newImageIDs *[]string) (int, error) {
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
		if zf.FileInfo().IsDir() || strings.HasPrefix(base, "__macosx") || !isAllowedImage(base) {
			continue
		}
		if added >= maxFilesPerUpload {
			break
		}
		if zf.UncompressedSize64 > uint64(maxFileBytes) {
			return 0, fmt.Errorf("entry %s exceeds per-file limit", name)
		}
		rc, err := zf.Open()
		if err != nil {
			continue
		}
		id := randomHex(16) + strings.ToLower(filepath.Ext(name))
		dst, err := os.Create(filepath.Join(dir, id))
		if err != nil {
			rc.Close()
			return 0, err
		}
		n, err := io.Copy(dst, io.LimitReader(rc, maxFileBytes+1))
		dst.Close()
		rc.Close()
		if err != nil || n > maxFileBytes {
			os.Remove(filepath.Join(dir, id))
			return 0, fmt.Errorf("entry %s exceeds per-file limit", name)
		}
		extracted += n
		if extracted > maxZipUncompressed {
			os.Remove(filepath.Join(dir, id))
			return 0, fmt.Errorf("zip uncompressed size exceeds limit (possible zip bomb)")
		}
		var iid string
		err = db.Pool.QueryRow(`INSERT INTO images (case_id, filename, stored_name, size_bytes) VALUES ($1,$2,$3,$4) RETURNING id`,
			caseID, name, id, n).Scan(&iid)
		if err != nil {
			return 0, err
		}
		*newImageIDs = append(*newImageIDs, iid)
		added++
	}
	return added, nil
}
