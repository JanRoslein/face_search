-- FaceSearch schema (PostgreSQL 16 + pgvector)
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      VARCHAR(6) UNIQUE NOT NULL CHECK (username ~ '^[0-9]{6}$'),
    password_hash TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('user','admin')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS sessions (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id           BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token_hash   TEXT UNIQUE NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at        TIMESTAMPTZ NOT NULL,
    csrf_expires_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);

CREATE TABLE IF NOT EXISTS api_tokens (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id      BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name         TEXT NOT NULL DEFAULT 'api',
    token_hash   TEXT UNIQUE NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS cases (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title       TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'ready' CHECK (status IN ('processing','ready','error','stopped')),
    image_count INTEGER NOT NULL DEFAULT 0,
    face_count  INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_cases_owner ON cases(owner_id);

CREATE TABLE IF NOT EXISTS case_shares (
    case_id    UUID NOT NULL REFERENCES cases(id) ON DELETE CASCADE,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    granted_by BIGINT NOT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (case_id, user_id)
);

CREATE TABLE IF NOT EXISTS images (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    case_id    UUID NOT NULL REFERENCES cases(id) ON DELETE CASCADE,
    filename   TEXT NOT NULL,
    stored_name TEXT NOT NULL,
    width      INTEGER,
    height     INTEGER,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    face_count INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_images_case ON images(case_id);

CREATE TABLE IF NOT EXISTS faces (
    id        UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    image_id  UUID NOT NULL REFERENCES images(id) ON DELETE CASCADE,
    bbox_x    INTEGER NOT NULL,
    bbox_y    INTEGER NOT NULL,
    bbox_w    INTEGER NOT NULL,
    bbox_h    INTEGER NOT NULL,
    det_score REAL NOT NULL,
    landmarks JSONB,
    embedding vector(512) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_faces_image ON faces(image_id);
CREATE INDEX IF NOT EXISTS idx_faces_embedding_hnsw ON faces USING hnsw (embedding vector_cosine_ops) WITH (m = 16, ef_construction = 64);

CREATE TABLE IF NOT EXISTS face_tags (
    id         BIGSERIAL PRIMARY KEY,
    face_id    UUID NOT NULL REFERENCES faces(id) ON DELETE CASCADE,
    user_id    BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    note       TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (face_id, user_id)
);

CREATE TABLE IF NOT EXISTS probe_images (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    stored_name TEXT NOT NULL,
    width       INTEGER,
    height      INTEGER,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS search_runs (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    query_source    TEXT NOT NULL,               -- 'face:<uuid>' or 'probe:<uuid>'
    query_embedding vector(512) NOT NULL,
    case_ids        UUID[] NOT NULL,
    threshold       REAL NOT NULL DEFAULT 0.35,
    top_k           INTEGER NOT NULL DEFAULT 100,
    hit_count       INTEGER NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_runs_user ON search_runs(user_id);

CREATE TABLE IF NOT EXISTS search_hits (
    id      BIGSERIAL PRIMARY KEY,
    run_id  UUID NOT NULL REFERENCES search_runs(id) ON DELETE CASCADE,
    face_id UUID NOT NULL REFERENCES faces(id) ON DELETE CASCADE,
    score   REAL NOT NULL,                       -- cosine similarity in [0..1] for normalized ArcFace vectors
    UNIQUE (run_id, face_id)
);
CREATE INDEX IF NOT EXISTS idx_hits_run_score ON search_hits(run_id, score DESC);

CREATE TABLE IF NOT EXISTS audit_log (
    id         BIGSERIAL PRIMARY KEY,
    user_id    BIGINT REFERENCES users(id) ON DELETE SET NULL,
    action     TEXT NOT NULL,
    target     TEXT NOT NULL DEFAULT '',
    ip         TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_log(created_at DESC);

-- migration (idempotent, re-applied at every startup): per-image processing status
ALTER TABLE images ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE images ADD COLUMN IF NOT EXISTS fail_reason TEXT;
-- backfill: rows processed before this column existed have width set by the pipeline
UPDATE images SET status='done' WHERE width IS NOT NULL AND status='pending';

-- migration: allow 'stopped' case status for user-initiated pause/stop
ALTER TABLE cases DROP CONSTRAINT IF EXISTS cases_status_check;
ALTER TABLE cases ADD CONSTRAINT cases_status_check CHECK (status IN ('processing','ready','error','stopped'));

-- migration: new cases should not be 'processing' before any images are uploaded.
-- Fix any existing empty cases stuck in processing, and fix the column default.
ALTER TABLE cases ALTER COLUMN status SET DEFAULT 'ready';
UPDATE cases SET status='ready', updated_at=now()
WHERE status='processing' AND image_count=0 AND NOT EXISTS (SELECT 1 FROM images i WHERE i.case_id=cases.id);
