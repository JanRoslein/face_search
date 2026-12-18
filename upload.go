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
	maxFileBytes       = 50 << 20                       // 50 MB per image
	maxZipBytes        = 512 << 20                      // compressed zip cap
	maxZipUncompressed = 1 << 30                        // total extracted cap (zip-bomb guard)
	allowedImageExts   = " .jpg .jpeg .png .webp .bmp " // space-padded both ends for the " ext " lookup
)

func isAllowedImage(name string) bool {
	return strings.Contains(allowedImageExts, " "+strings.ToLower(filepath.Ext(name))+" ")
}

func isAllowedImageMIME(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	if mime == "" || mime == "application/octet-stream" || mime == "binary/octet-stream" {
		return true // unknown/generic; rely on magic bytes
	}
	return strings.HasPrefix(mime, "image/")
}

// sanitizeFilename strips any path components; only the base name survives.
func sanitizeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" {
		return "image.jpg"
	}
	return name
}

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

func (w *WorkerPool) caseStatus(caseID string) string {
	var st string
	if err := w.db.Pool.QueryRow(`SELECT status FROM cases WHERE id=$1`, caseID).Scan(&st); err != nil {
		return ""
	}
	return st
}

func (w *WorkerPool) processJob(j job) {
	for _, imageID := range j.imageIDs {
		if w.caseStatus(j.caseID) == "stopped" {
			return // user requested stop; pending images remain pending for a future resume
		}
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
	if w.caseStatus(caseID) == "stopped" {
		return
	}
	// Atomically claim the image so duplicate queue deliveries don't double-process it.
	var stored string
	err := w.db.Pool.QueryRow(`UPDATE images SET status='processing' WHERE id=$1 AND status='pending' RETURNING stored_name`, imageID).Scan(&stored)
	if err == sql.ErrNoRows {
		return // already claimed/done/failed
	}
	if err != nil {
		log.Printf("image %s: claim failed: %v", imageID, err)
		markImageFailed(imageID, "db claim failed")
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
		w.db.Pool.Exec(`UPDATE cases SET status='ready', updated_at=now() WHERE id=$1 AND status NOT IN ('error','stopped')`, caseID)
	}
}

// RecoverStuckCases re-queues images that were never processed (server restart).
func (w *WorkerPool) RecoverStuckCases() (int, error) {
	// Reset images that were claimed ('processing') by a previous process that crashed.
	db.Pool.Exec(`UPDATE images SET status='pending' WHERE status='processing'`)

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
		irows, err := w.db.Pool.Query(`SELECT id FROM images WHERE case_id=$1 AND status='pending' ORDER BY created_at`, cid)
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
	if !isUUID(caseID) {
		return false
	}
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil {
		return false
	}
	return owner == u.ID || u.Role == "admin"
}

// ingestMultipart parses the multipart body (form field "files": one .zip or
// many images), stores files, registers image rows and enqueues processing.
// Returns (acceptedCount, errKey, rejects); errKey is "" on success.
func ingestMultipart(c *gin.Context, caseID string) (int, string, []uploadReject) {
	if ct := c.GetHeader("Content-Type"); !strings.HasPrefix(ct, "multipart/form-data") {
		return 0, "bad_upload", nil
	}
	// The CSRF middleware already parsed multipart bodies; this is a no-op
	// in that case and covers direct API-style calls.
	if err := c.Request.ParseMultipartForm(64 << 20); err != nil {
		return 0, "bad_upload", nil
	}

	dir := filepath.Join(cfg.DataDir, "uploads", caseID)
	os.MkdirAll(dir, 0o750)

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
			mime := fh.Header.Get("Content-Type")
			if !isAllowedImage(name) || !isAllowedImageMIME(mime) {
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
		// Enqueue all pending images (includes newly inserted ones and any left from a previous stop).
		rows, err := db.Pool.Query(`SELECT id FROM images WHERE case_id=$1 AND status='pending' ORDER BY created_at`, caseID)
		if err == nil {
			var pendingIDs []string
			for rows.Next() {
				var id string
				rows.Scan(&id)
				pendingIDs = append(pendingIDs, id)
			}
			rows.Close()
			workers.Enqueue(caseID, pendingIDs)
		} else {
			workers.Enqueue(caseID, newImageIDs)
		}
	}
	settleCaseIfIdle(caseID)
	if len(rejects) > 0 {
		uploadFlash.Set("up:"+caseID, struct {
			Accepted int
			Rejects  []uploadReject
		}{added, rejects})
	}
	return added, errKey, rejects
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

func wantsJSON(c *gin.Context) bool {
	return c.GetHeader("X-Requested-With") == "fetch" || strings.Contains(c.GetHeader("Accept"), "application/json")
}

func UploadHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canManageCase(u, caseID) {
		if wantsJSON(c) {
			c.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		} else {
			c.AbortWithStatus(http.StatusForbidden)
		}
		return
	}
	log.Printf("upload: case=%s user=%d content_length=%d", caseID, u.ID, c.Request.ContentLength)
	added, errKey, rejects := ingestMultipart(c, caseID)
	log.Printf("upload result: case=%s accepted=%d rejected=%d err=%s", caseID, added, len(rejects), errKey)
	if added > 0 {
		db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "images_uploaded", fmt.Sprintf("%s:%d", caseID, added), c.ClientIP())
	}
	if wantsJSON(c) {
		resp := gin.H{"accepted": added, "rejected": len(rejects), "status": "processing"}
		if len(rejects) > 0 {
			resp["rejected_files"] = rejects
		}
		if errKey != "" {
			resp["error"] = errKey
			c.JSON(http.StatusBadRequest, resp)
			return
		}
		c.JSON(200, resp)
		return
	}
	if errKey != "" {
		c.Redirect(http.StatusFound, "/case/"+caseID+"?up_err="+errKey)
		return
	}
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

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
