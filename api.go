package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// ---------- Bearer token auth for the REST API ----------

func apiAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.GetHeader("Authorization")
		if !strings.HasPrefix(h, "Bearer ") {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		raw := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		sum := sha256.Sum256([]byte(raw))
		var userID int64
		var expires *time.Time
		err := db.Pool.QueryRow(`SELECT user_id, expires_at FROM api_tokens WHERE token_hash=$1`, hex.EncodeToString(sum[:])).Scan(&userID, &expires)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid token"})
			return
		}
		if expires != nil && time.Now().After(*expires) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "token expired"})
			return
		}
		var u User
		err = db.Pool.QueryRow(`SELECT id, username, display_name, role, created_at FROM users WHERE id=$1`, userID).
			Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.CreatedAt)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "user gone"})
			return
		}
		db.Pool.Exec(`UPDATE api_tokens SET last_used_at=now() WHERE token_hash=$1 AND (last_used_at IS NULL OR last_used_at < now() - interval '60 seconds')`, hex.EncodeToString(sum[:]))
		c.Set("user", u)
		c.Next()
	}
}

func apiUser(c *gin.Context) User { return c.MustGet("user").(User) }

// ---------- handlers ----------

func APIMe(c *gin.Context) {
	u := apiUser(c)
	c.JSON(200, gin.H{"id": u.ID, "username": u.Username, "display_name": u.DisplayName, "role": u.Role})
}

func APICasesList(c *gin.Context) {
	u := apiUser(c)
	cases, err := listAccessibleCases(u.ID)
	if err != nil {
		c.JSON(500, gin.H{"error": "db"})
		return
	}
	out := make([]map[string]any, 0, len(cases))
	for _, cs := range cases {
		out = append(out, caseJSON(cs))
	}
	c.JSON(200, out)
}

func caseJSON(cs CaseRow) map[string]any {
	return map[string]any{
		"id": cs.ID, "title": cs.Title, "description": cs.Description, "status": cs.Status,
		"image_count": cs.ImageCount, "face_count": cs.FaceCount, "processed_count": cs.ProcessedCount, "failed_count": cs.FailedCount,
		"owner":      cs.IsOwner,
		"created_at": cs.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func APICaseCreate(c *gin.Context) {
	u := apiUser(c)
	var body struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Title) == "" {
		c.JSON(400, gin.H{"error": "title is required"})
		return
	}
	var id string
	// New cases start ready; processing begins only after images are uploaded.
	err := db.Pool.QueryRow(`INSERT INTO cases (owner_id, title, description, status) VALUES ($1,$2,$3,'ready') RETURNING id`,
		u.ID, strings.TrimSpace(body.Title), body.Description).Scan(&id)
	if err != nil {
		c.JSON(500, gin.H{"error": "db"})
		return
	}
	db.Audit(nullID(u.ID), "api_case_created", id, c.ClientIP())
	c.JSON(201, map[string]any{"id": id})
}

func APICaseGet(c *gin.Context) {
	u := apiUser(c)
	caseID := c.Param("id")
	if !canAccessCase(u.ID, caseID) {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	var cs CaseRow
	err := db.Pool.QueryRow(`SELECT id, owner_id, title, description, status, image_count, face_count, (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status IN ('done','failed')), (SELECT count(*) FROM images i WHERE i.case_id=c.id AND i.status='failed'), created_at FROM cases c WHERE id=$1`, caseID).
		Scan(&cs.ID, &cs.OwnerID, &cs.Title, &cs.Description, &cs.Status, &cs.ImageCount, &cs.FaceCount, &cs.ProcessedCount, &cs.FailedCount, &cs.CreatedAt)
	if err != nil {
		c.AbortWithStatusJSON(404, gin.H{"error": "not found"})
		return
	}
	cs.IsOwner = cs.OwnerID == u.ID

	type imgOut struct {
		ID        string `json:"id"`
		Filename  string `json:"filename"`
		URL       string `json:"url"`
		FaceCount int    `json:"face_count"`
	}
	var images []imgOut
	rows, _ := db.Pool.Query(`SELECT id, filename, face_count FROM images WHERE case_id=$1 ORDER BY created_at`, caseID)
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var im imgOut
			rows.Scan(&im.ID, &im.Filename, &im.FaceCount)
			im.URL = "/img/" + im.ID
			images = append(images, im)
		}
	}
	c.JSON(200, mergeMaps(caseJSON(cs), map[string]any{"images": images}))
}

func APICaseDelete(c *gin.Context) {
	u := apiUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) {
		c.AbortWithStatusJSON(404, gin.H{"error": "not found"})
		return
	}
	var owner int64
	if err := db.Pool.QueryRow(`SELECT owner_id FROM cases WHERE id=$1`, caseID).Scan(&owner); err != nil || (owner != u.ID && u.Role != "admin") {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	db.Pool.Exec(`DELETE FROM cases WHERE id=$1`, caseID)
	removeCaseFiles(caseID)
	invalidateCaseAccess(caseID)
	cacheStats.Delete("stats")
	db.Audit(nullID(u.ID), "api_case_deleted", caseID, c.ClientIP())
	c.JSON(200, gin.H{"deleted": true})
}

func APICaseUpload(c *gin.Context) {
	u := apiUser(c)
	caseID := c.Param("id")
	if !canManageCase(u, caseID) {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	added, errKey, rejects := ingestMultipart(c, caseID)
	if errKey != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": errKey, "accepted": added, "rejected": len(rejects)})
		return
	}
	db.Audit(nullID(u.ID), "api_images_uploaded", caseID+":"+itoa(added), c.ClientIP())
	c.JSON(202, gin.H{"accepted": added, "rejected": len(rejects), "status": "processing"})
}

func APICaseFaces(c *gin.Context) {
	u := apiUser(c)
	caseID := c.Param("id")
	if !isUUID(caseID) || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	limit := parseTopK(c.DefaultQuery("limit", "200"), 200)
	q := `SELECT f.id, i.filename, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, f.det_score,
			EXISTS(SELECT 1 FROM face_tags t WHERE t.face_id=f.id AND t.user_id=$2)
			FROM faces f JOIN images i ON i.id=f.image_id WHERE i.case_id=$1`
	args := []any{caseID, u.ID}
	if imgID := c.Query("image_id"); imgID != "" {
		if !isUUID(imgID) {
			c.JSON(400, gin.H{"error": "bad image_id"})
			return
		}
		q += ` AND f.image_id=$3`
		args = append(args, imgID)
	}
	q += ` ORDER BY f.det_score DESC LIMIT $` + itoa(len(args)+1)
	args = append(args, limit)
	rows, err := db.Pool.Query(q, args...)
	if err != nil {
		c.JSON(500, gin.H{"error": "db"})
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, file string
		var bx, by, bw, bh int
		var score float64
		var tagged bool
		rows.Scan(&id, &file, &bx, &by, &bw, &bh, &score, &tagged)
		out = append(out, map[string]any{
			"id": id, "filename": file, "bbox": [4]int{bx, by, bw, bh},
			"det_score": score, "tagged_by_you": tagged,
		})
	}
	c.JSON(200, out)
}

func APISearchCreate(c *gin.Context) {
	u := apiUser(c)
	var body struct {
		CaseIDs     []string `json:"case_ids"`
		QueryFaceID string   `json:"query_face_id"`
		ProbeB64    string   `json:"probe_b64"`
		TopK        int      `json:"top_k"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(400, gin.H{"error": "bad json"})
		return
	}
	q := &searchQuery{CaseIDs: body.CaseIDs, QueryFaceID: body.QueryFaceID, TopK: body.TopK, ProbeName: "probe.jpg"}
	if body.ProbeB64 != "" {
		raw, err := base64.StdEncoding.DecodeString(body.ProbeB64)
		if err != nil || len(raw) > maxFileBytes {
			c.JSON(400, gin.H{"error": "invalid probe_b64"})
			return
		}
		q.ProbeBytes = raw
	}
	runID, err := q.createSearchRun(u.ID)
	if err != nil {
		c.JSON(400, gin.H{"error": searchErrKey(err)})
		return
	}
	var hits int
	db.Pool.QueryRow(`SELECT hit_count FROM search_runs WHERE id=$1`, runID).Scan(&hits)
	db.Audit(nullID(u.ID), "api_search_run", runID, c.ClientIP())
	c.JSON(201, gin.H{"run_id": runID, "hit_count": hits})
}

func APISearchGet(c *gin.Context) {
	u := apiUser(c)
	runID := c.Param("id")
	var userID int64
	err := db.Pool.QueryRow(`SELECT user_id FROM search_runs WHERE id=$1`, runID).Scan(&userID)
	if err != nil || userID != u.ID {
		c.AbortWithStatusJSON(404, gin.H{"error": "not found"})
		return
	}
	rows, _ := db.Pool.Query(`SELECT h.face_id, i.id, i.filename, c.title, f.bbox_x, f.bbox_y, f.bbox_w, f.bbox_h, h.score
		FROM search_hits h JOIN faces f ON f.id=h.face_id JOIN images i ON i.id=f.image_id JOIN cases c ON c.id=i.case_id
		WHERE h.run_id=$1 ORDER BY h.score DESC`, runID)
	hits := []map[string]any{}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var fid, imageID, file, ct string
			var bx, by, bw, bh int
			var sc float64
			rows.Scan(&fid, &imageID, &file, &ct, &bx, &by, &bw, &bh, &sc)
			hits = append(hits, map[string]any{
				"face_id": fid, "image_id": imageID, "filename": file, "case": ct, "bbox": [4]int{bx, by, bw, bh}, "score": round4(sc),
			})
		}
	}
	c.JSON(200, gin.H{"run_id": runID, "hits": hits})
}

func APITagFace(c *gin.Context) {
	u := apiUser(c)
	faceID := c.Param("id")
	var body struct {
		Note string `json:"note"`
	}
	c.ShouldBindJSON(&body)
	var caseID string
	if err := db.Pool.QueryRow(`SELECT i.case_id FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, faceID).Scan(&caseID); err != nil || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	db.Pool.Exec(`INSERT INTO face_tags (face_id, user_id, note) VALUES ($1,$2,$3) ON CONFLICT (face_id,user_id) DO UPDATE SET note=EXCLUDED.note`, faceID, u.ID, body.Note)
	c.JSON(200, gin.H{"tagged": true})
}

func APIUntagFace(c *gin.Context) {
	u := apiUser(c)
	faceID := c.Param("id")
	var caseID string
	if err := db.Pool.QueryRow(`SELECT i.case_id FROM faces f JOIN images i ON i.id=f.image_id WHERE f.id=$1`, faceID).Scan(&caseID); err != nil || !canAccessCase(u.ID, caseID) {
		c.AbortWithStatusJSON(403, gin.H{"error": "forbidden"})
		return
	}
	db.Pool.Exec(`DELETE FROM face_tags WHERE face_id=$1 AND user_id=$2`, faceID, u.ID)
	c.JSON(200, gin.H{"tagged": false})
}

func APIMyStats(c *gin.Context) {
	u := apiUser(c)
	images, withFaces, faces := userFaceStats(u.ID)
	cases, _ := listAccessibleCases(u.ID)
	c.JSON(200, gin.H{"cases": len(cases), "images": images,
		"images_with_faces": withFaces, "faces": faces})
}

func APIStats(c *gin.Context) {
	u := apiUser(c)
	if u.Role != "admin" {
		c.AbortWithStatusJSON(403, gin.H{"error": "admin only"})
		return
	}
	cacheStats.Delete("stats")
	c.JSON(200, adminStats())
}

// ---------- small helpers ----------

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: true} }

func itoa(n int) string { return strconv.Itoa(n) }

func mergeMaps(a, b map[string]any) map[string]any {
	for k, v := range b {
		a[k] = v
	}
	return a
}
