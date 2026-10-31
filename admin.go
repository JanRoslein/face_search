package main

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type AdminUserRow struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
	CreatedAt   time.Time
	Cases       int
	Faces       int
}

func adminStats() map[string]any {
	if v, ok := cacheStats.Get("stats"); ok {
		return v.(map[string]any)
	}
	var users, casesN, imagesN, facesN, runsN int
	var storage int64
	db.Pool.QueryRow(`SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM cases),
		(SELECT count(*) FROM images), (SELECT count(*) FROM faces), (SELECT count(*) FROM search_runs)`).
		Scan(&users, &casesN, &imagesN, &facesN, &runsN)
	db.Pool.QueryRow(`SELECT COALESCE(sum(size_bytes),0) FROM images`).Scan(&storage)
	out := map[string]any{
		"Users": users, "Cases": casesN, "Images": imagesN, "Faces": facesN,
		"Runs": runsN, "Storage": storage,
	}
	cacheStats.Set("stats", out)
	return out
}

func countAdmins() int {
	var n int
	db.Pool.QueryRow(`SELECT count(*) FROM users WHERE role='admin'`).Scan(&n)
	return n
}

func AdminPage(c *gin.Context) {
	stats := adminStats()

	var users []AdminUserRow
	rows, err := db.Pool.Query(`SELECT u.id, u.username, u.display_name, u.role, u.created_at,
		(SELECT count(*) FROM cases c WHERE c.owner_id=u.id),
		(SELECT count(*) FROM faces f JOIN images i ON i.id=f.image_id JOIN cases cc ON cc.id=i.case_id WHERE cc.owner_id=u.id)
		FROM users u ORDER BY u.created_at`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var r AdminUserRow
			rows.Scan(&r.ID, &r.Username, &r.DisplayName, &r.Role, &r.CreatedAt, &r.Cases, &r.Faces)
			users = append(users, r)
		}
	}

	type auditRow struct {
		When   time.Time
		User   string
		Action string
		Target string
		IP     string
	}
	var audits []auditRow
	arows, err := db.Pool.Query(`SELECT a.created_at, COALESCE(u.username,'system'), a.action, a.target, a.ip FROM audit_log a LEFT JOIN users u ON u.id=a.user_id ORDER BY a.created_at DESC LIMIT 50`)
	if err == nil {
		defer arows.Close()
		for arows.Next() {
			var r auditRow
			arows.Scan(&r.When, &r.User, &r.Action, &r.Target, &r.IP)
			audits = append(audits, r)
		}
	}

	renderPage(c, 200, "admin", gin.H{
		"Stats": stats, "Users": users, "Audits": audits,
		"Msg": c.Query("msg"), "Err": c.Query("err"),
	})
}

func AdminAddUserHandler(c *gin.Context) {
	admin := currentUser(c)
	username := strings.TrimSpace(c.PostForm("username"))
	password := c.PostForm("password")
	displayName := strings.TrimSpace(c.PostForm("display_name"))
	role := c.DefaultPostForm("role", "user")
	if role != "admin" && role != "user" {
		role = "user"
	}

	var errKey string
	switch {
	case !usernameRe.MatchString(username):
		errKey = "err_username_format"
	case len(password) < 8:
		errKey = "err_password_short"
	default:
		hash, err := hashPassword(password)
		if err != nil {
			c.Error(err)
			c.Status(500)
			return
		}
		var id int64
		err = db.Pool.QueryRow(`INSERT INTO users (username, password_hash, display_name, role) VALUES ($1,$2,$3,$4) RETURNING id`,
			username, hash, displayName, role).Scan(&id)
		if err != nil {
			errKey = "err_user_exists"
		} else {
			db.Audit(sql.NullInt64{Int64: admin.ID, Valid: true}, "user_created", fmt.Sprintf("%s(%d)", username, id), c.ClientIP())
			cacheStats.Delete("stats")
			c.Redirect(http.StatusFound, "/admin?msg=user_ok")
			return
		}
	}
	c.Redirect(http.StatusFound, "/admin?err="+errKey)
}

// AdminDeleteUserHandler removes a user; FK cascades remove their sessions,
// tokens, cases (and therefore images/faces/shares/tags/runs).
func AdminDeleteUserHandler(c *gin.Context) {
	admin := currentUser(c)
	var targetID int64
	fmt.Sscanf(c.PostForm("user_id"), "%d", &targetID)
	if targetID == admin.ID {
		c.Redirect(http.StatusFound, "/admin?err=self_delete")
		return
	}
	var uname string
	db.Pool.QueryRow(`SELECT username FROM users WHERE id=$1`, targetID).Scan(&uname)
	var targetRole string
	db.Pool.QueryRow(`SELECT role FROM users WHERE id=$1`, targetID).Scan(&targetRole)
	if targetRole == "admin" && countAdmins() <= 1 {
		c.Redirect(http.StatusFound, "/admin?err=last_admin")
		return
	}
	res, err := db.Pool.Exec(`DELETE FROM users WHERE id=$1`, targetID)
	if err == nil {
		n, _ := res.RowsAffected()
		if n > 0 {
			db.Audit(sql.NullInt64{Int64: admin.ID, Valid: true}, "user_deleted", uname, c.ClientIP())
			cacheStats.Delete("stats")
			c.Redirect(http.StatusFound, "/admin?msg=user_ok")
			return
		}
	}
	c.Redirect(http.StatusFound, "/admin?err=not_found")
}

func AdminSetRoleHandler(c *gin.Context) {
	admin := currentUser(c)
	var targetID int64
	fmt.Sscanf(c.PostForm("user_id"), "%d", &targetID)
	role := c.DefaultPostForm("role", "user")
	if role != "admin" && role != "user" {
		role = "user"
	}
	var targetRole string
	db.Pool.QueryRow(`SELECT role FROM users WHERE id=$1`, targetID).Scan(&targetRole)
	if targetRole == "admin" && role != "admin" && countAdmins() <= 1 {
		c.Redirect(http.StatusFound, "/admin?err=last_admin")
		return
	}
	db.Pool.Exec(`UPDATE users SET role=$1 WHERE id=$2`, role, targetID)
	db.Audit(sql.NullInt64{Int64: admin.ID, Valid: true}, "user_role_changed", fmt.Sprintf("%d:%s", targetID, role), c.ClientIP())
	c.Redirect(http.StatusFound, "/admin")
}
