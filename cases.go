package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// ---------- access control ----------

func canAccessCase(userID int64, caseID string) bool {
	if !isUUID(caseID) {
		return false
	}
	key := fmt.Sprintf("acc:%d:%s", userID, caseID)
	if v, ok := cacheAccess.Get(key); ok {
		return v.(bool)
	}
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM (
			SELECT 1 FROM cases WHERE id=$1 AND owner_id=$2
			UNION ALL
			SELECT 1 FROM case_shares WHERE case_id=$1 AND user_id=$2) x`, caseID, userID).Scan(&n)
	ok := n > 0
	cacheAccess.Set(key, ok)
	return ok
}

func invalidateCaseAccess(caseID string) {
	// cache keys are per-user; shares must take effect immediately.
	cacheAccess.DeleteSuffix(":" + caseID)
}

type CaseRow struct {
	ID             string
	OwnerID        int64
	Title          string
	Description    string
	Status         string
	ImageCount     int
	FaceCount      int
	ProcessedCount int
	FailedCount    int
	PendingCount   int
	CreatedAt      time.Time
	IsOwner        bool
	OwnerName      string
}

func listAccessibleCases(userID int64) ([]CaseRow, error) {
	rows, err := db.Pool.Query(`
		SELECT c.id, c.owner_id, c.title, c.description, c.status, c.image_count, c.face_count,
		       (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status IN ('done','failed')),
		       (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='failed'),
		       (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='pending'),
		       c.created_at,
		       (c.owner_id = $1), COALESCE(u.display_name, u.username)
		FROM cases c JOIN users u ON u.id = c.owner_id
		WHERE c.owner_id = $1 OR EXISTS (SELECT 1 FROM case_shares s WHERE s.case_id = c.id AND s.user_id = $1)
		ORDER BY c.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CaseRow
	for rows.Next() {
		var cr CaseRow
		if err := rows.Scan(&cr.ID, &cr.OwnerID, &cr.Title, &cr.Description, &cr.Status, &cr.ImageCount, &cr.FaceCount, &cr.ProcessedCount, &cr.FailedCount, &cr.PendingCount, &cr.CreatedAt, &cr.IsOwner, &cr.OwnerName); err != nil {
			return nil, err
		}
		out = append(out, cr)
	}
	return out, rows.Err()
}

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

// ---------- dashboard ----------

func DashboardPage(c *gin.Context) {
	u := currentUser(c)
	cases, _ := listAccessibleCases(u.ID)
	var myCount, sharedCount int
	for _, cs := range cases {
		if cs.IsOwner {
			myCount++
		} else {
			sharedCount++
		}
	}
	imagesN, withFacesN, facesN := userFaceStats(u.ID)
	renderPage(c, 200, "dashboard", gin.H{
		"Cases":           cases,
		"MyCount":         myCount,
		"SharedCount":     sharedCount,
		"ImagesWithFaces": withFacesN,
		"TotalFaces":      facesN,
		"TotalImages":     imagesN,
		"Err":             c.Query("err"),
	})
}

func CreateCaseHandler(c *gin.Context) {
	u := currentUser(c)
	title := strings.TrimSpace(c.PostForm("title"))
	desc := strings.TrimSpace(c.PostForm("description"))
	if title == "" {
		c.Redirect(http.StatusFound, "/?err=case_title_required")
		return
	}
	var id string
	// New cases start as 'ready' (no images to index yet). Status becomes
	// 'processing' only when images are actually uploaded/enqueued.
	err := db.Pool.QueryRow(`INSERT INTO cases (owner_id, title, description, status) VALUES ($1,$2,$3,'ready') RETURNING id`,
		u.ID, title, desc).Scan(&id)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "case_created", id, c.ClientIP())
	c.Redirect(http.StatusFound, "/case/"+id)
}

// ---------- case detail ----------

type FaceRow struct {
	ID        string
	ImageID   string
	BBoxX     int
	BBoxY     int
	BBoxW     int
	BBoxH     int
	Score     float64
	Tagged    bool
	Landmarks string
}

type ImageRow struct {
	ID         string
	Filename   string
	Width      int
	Height     int
	SizeBytes  int64
	FaceCount  int
	Status     string
	FailReason sql.NullString
	Faces      []FaceRow
	URL        string
}

// CaseStatusJSON returns machine-readable progress for the UI's polling loop.
func CaseStatusJSON(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	var cr CaseRow
	var pendingCount int
	err := db.Pool.QueryRow(`SELECT id, owner_id, title, description, status, image_count, face_count,
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status IN ('done','failed')),
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='failed'),
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='pending'),
		created_at
		FROM cases c WHERE id=$1`, caseID).Scan(&cr.ID, &cr.OwnerID, &cr.Title, &cr.Description,
		&cr.Status, &cr.ImageCount, &cr.FaceCount, &cr.ProcessedCount, &cr.FailedCount, &pendingCount, &cr.CreatedAt)
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.JSON(200, gin.H{
		"status":          cr.Status,
		"image_count":     cr.ImageCount,
		"processed_count": cr.ProcessedCount,
		"failed_count":    cr.FailedCount,
		"pending_count":   pendingCount,
		"face_count":      cr.FaceCount,
	})
}

func CaseDetailPage(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	var cr CaseRow
	err := db.Pool.QueryRow(`SELECT id, owner_id, title, description, status, image_count, face_count,
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status IN ('done','failed')),
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='failed'),
		(SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='pending'),
		created_at
		FROM cases c WHERE id=$1`, caseID).Scan(&cr.ID, &cr.OwnerID, &cr.Title, &cr.Description,
		&cr.Status, &cr.ImageCount, &cr.FaceCount, &cr.ProcessedCount, &cr.FailedCount, &cr.PendingCount, &cr.CreatedAt)
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	cr.IsOwner = cr.OwnerID == u.ID

	var images []ImageRow
	rows, err := db.Pool.Query(`SELECT id, filename, COALESCE(width,0), COALESCE(height,0), size_bytes, face_count, status, fail_reason FROM images WHERE case_id=$1 ORDER BY created_at`, caseID)
	if err != nil {
		c.Error(err)
		c.Status(500)
		return
	}
	for rows.Next() {
		var im ImageRow
		if err := rows.Scan(&im.ID, &im.Filename, &im.Width, &im.Height, &im.SizeBytes, &im.FaceCount, &im.Status, &im.FailReason); err != nil {
			log.Printf("case %s: scan image row: %v", caseID, err)
			continue
		}
		im.URL = "/img/" + im.ID
		images = append(images, im)
	}
	rows.Close()

	if len(images) > 0 {
		frows, err := db.Pool.Query(`SELECT f.id, f.image_id, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, f.det_score, f.landmarks,
			EXISTS(SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$1)
			FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$2 ORDER BY f.image_id, f.bbox_y`, u.ID, caseID)
		if err == nil {
			defer frows.Close()
			faceByImage := map[string][]FaceRow{}
			for frows.Next() {
				var fr FaceRow
				frows.Scan(&fr.ID, &fr.ImageID, &fr.BBoxX, &fr.BBoxY, &fr.BBoxW, &fr.BBoxH, &fr.Score, &fr.Landmarks, &fr.Tagged)
				faceByImage[fr.ImageID] = append(faceByImage[fr.ImageID], fr)
			}
			for i := range images {
				images[i].Faces = faceByImage[images[i].ID]
			}
		}
	}

	var shares []map[string]any
	srows, err := db.Pool.Query(`SELECT s.user_id, u.username, COALESCE(u.display_name,''), s.created_at FROM case_shares s JOIN users u ON u.id=s.user_id WHERE s.case_id=$1 ORDER BY s.created_at`, caseID)
	if err == nil {
		defer srows.Close()
		for srows.Next() {
			var uid int64
			var uname, dname string
			var at time.Time
			srows.Scan(&uid, &uname, &dname, &at)
			shares = append(shares, map[string]any{"UserID": uid, "Username": uname, "Name": dname})
		}
	}

	var upRejected struct {
		Accepted int
		Rejects  []uploadReject
	}
	if v, ok := uploadFlash.Get("up:" + caseID); ok {
		uploadFlash.Delete("up:" + caseID)
		upRejected = v.(struct {
			Accepted int
			Rejects  []uploadReject
		})
	}

	var taggedCount int
	db.Pool.QueryRow(`SELECT count(*) FROM face_tags t JOIN faces f ON f.id=t.face_id JOIN images i ON i.id=f.image_id WHERE i.case_id=$1`, caseID).Scan(&taggedCount)

	renderPage(c, 200, "case_detail", gin.H{
		"Case":        cr,
		"Images":      images,
		"Shares":      shares,
		"UpErr":       c.Query("up_err"),
		"ShareErr":    c.Query("share_err"),
		"UpRejected":  upRejected,
		"TaggedCount": taggedCount,
	})
}

func StopCaseHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canManageCase(u, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	db.Pool.Exec(`UPDATE cases SET status='stopped', updated_at=now() WHERE id=$1 AND status='processing'`, caseID)
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "case_stopped", caseID, c.ClientIP())
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

func ResumeCaseHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !canManageCase(u, caseID) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	// Only resume when there is pending work.
	var pending int
	db.Pool.QueryRow(`SELECT count(*) FROM images WHERE case_id=$1 AND status='pending'`, caseID).Scan(&pending)
	if pending == 0 {
		settleCaseIfIdle(caseID)
		c.Redirect(http.StatusFound, "/case/"+caseID)
		return
	}
	db.Pool.Exec(`UPDATE cases SET status='processing', updated_at=now() WHERE id=$1`, caseID)
	rows, err := db.Pool.Query(`SELECT id FROM images WHERE case_id=$1 AND status='pending' ORDER BY created_at`, caseID)
	if err == nil {
		var ids []string
		for rows.Next() {
			var id string
			rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		workers.Enqueue(caseID, ids)
	}
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "case_resumed", caseID, c.ClientIP())
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

func DeleteCaseHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil || (owner != u.ID && u.Role != "admin") {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID) // cascades images/faces/shares/tags
	removeCaseFiles(caseID)
	invalidateCaseAccess(caseID)
	cacheStats.Delete("stats")
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "case_deleted", caseID, c.ClientIP())
	c.Redirect(http.StatusFound, "/")
}

// ---------- sharing ----------

func ShareHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil || (owner != u.ID && u.Role != "admin") {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	username := strings.TrimSpace(c.PostForm("username"))
	var target int64
	err := db.Pool.QueryRow(`SELECT id FROM users WHERE username=$1`, username).Scan(&target)
	if err != nil {
		c.Redirect(http.StatusFound, "/case/"+caseID+"?share_err=not_found")
		return
	}
	if target == owner {
		c.Redirect(http.StatusFound, "/case/"+caseID+"?share_err=self")
		return
	}
	db.Pool.Exec(`INSERT INTO case_shares (case_id, user_id, granted_by) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, caseID, target, u.ID)
	invalidateCaseAccess(caseID)
	db.Audit(sql.NullInt64{Int64: u.ID, Valid: true}, "case_shared", caseID+":"+username, c.ClientIP())
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

func UnshareHandler(c *gin.Context) {
	u := currentUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil || (owner != u.ID && u.Role != "admin") {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	target := c.PostForm("user_id")
	var tid int64
	fmt.Sscanf(target, "%d", &tid)
	db.Pool.Exec(`DELETE FROM case_shares WHERE case_id=$1 AND user_id=$2`, caseID, tid)
	invalidateCaseAccess(caseID)
	c.Redirect(http.StatusFound, "/case/"+caseID)
}

// ---------- image serving (authenticated + access-checked) ----------

func ServeImage(c *gin.Context) {
	u := currentUser(c)
	id := c.Param("id")
	var caseID, stored string
	err := db.Pool.QueryRow(`SELECT case_id, stored_name FROM images WHERE id=$1`, id).Scan(&caseID, &stored)
	if err != nil || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ext := strings.ToLower(filepath.Ext(stored))
	if !isAllowedImage("x" + ext) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	p := filepath.Join(cfg.DataDir, "uploads", caseID, stored)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, max-age=3600")
	c.File(p)
}

func ServeProbe(c *gin.Context) {
	u := currentUser(c)
	id := c.Param("id")
	var stored string
	err := db.Pool.QueryRow(`SELECT stored_name FROM probe_images WHERE id=$1 AND user_id=$2`, id, u.ID).Scan(&stored)
	if err != nil {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ext := strings.ToLower(filepath.Ext(stored))
	if !isAllowedImage("x" + ext) {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	p := filepath.Join(cfg.DataDir, "probes", stored)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, max-age=3600")
	c.File(p)
}

func removeCaseFiles(caseID string) {
	if !isUUID(caseID) {
		return
	}
	os.RemoveAll(filepath.Join(cfg.DataDir, "uploads", caseID))
}
