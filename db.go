package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

type DB struct {
	Pool *sql.DB
}

func OpenDB(dsn string) (*DB, error) {
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(20)
	pool.SetMaxIdleConns(5)
	pool.SetConnMaxLifetime(time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := pool.PingContext(ctx); err != nil {
		return nil, err
	}
	return &DB{Pool: pool}, nil
}

func (d *DB) Close() error { return d.Pool.Close() }

// ApplySchema runs an idempotent schema file at startup.
func (d *DB) ApplySchema(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, err = d.Pool.ExecContext(ctx, string(raw))
	return err
}

func (d *DB) CleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.Pool.Exec(`DELETE FROM sessions WHERE expires_at < now()`)
			d.Pool.Exec(`DELETE FROM api_tokens WHERE expires_at IS NOT NULL AND expires_at < now()`)
			log.Println("cleanup: purged expired sessions/tokens")
		}
	}
}

func (d *DB) Audit(userID sql.NullInt64, action, target, ip string) {
	d.Pool.Exec(`INSERT INTO audit_log (user_id, action, target, ip) VALUES ($1,$2,$3,$4)`,
		userID, action, target, ip)
}

// vecLiteral renders a float slice as a pgvector literal: '[0.1,0.2,...]'
func vecLiteral(v []float32) string {
	parts := make([]string, len(v))
	for i, f := range v {
		parts[i] = strconv.FormatFloat(float64(f), 'g', -1, 32)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// parseVecText parses a pgvector text form '[0.1,0.2,...]' back into floats.
func parseVecText(s string) ([]float32, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return []float32{}, nil
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	s = strings.TrimSpace(s)
	if s == "" {
		return []float32{}, nil
	}
	parts := strings.Split(s, ",")
	out := make([]float32, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 32)
		if err != nil {
			return nil, fmt.Errorf("bad vector component %q: %w", p, err)
		}
		out[i] = float32(f)
	}
	return out, nil
}
