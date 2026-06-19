-- +goose Up
CREATE TYPE job_kind AS ENUM ('create_zip', 'extract_zip', 'upload_extract');

CREATE TYPE job_status AS ENUM ('pending', 'running', 'succeeded', 'failed');

CREATE TABLE vfs_jobs (
    job_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    job_kind job_kind NOT NULL,
    status job_status NOT NULL DEFAULT 'pending',
    request_payload JSONB NOT NULL DEFAULT '{}',
    result_payload JSONB NOT NULL DEFAULT '{}',
    error_text TEXT NOT NULL DEFAULT '',
    claimed_by TEXT,
    claim_expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_vfs_jobs_status ON vfs_jobs(status);

-- +goose Down
DROP TABLE IF EXISTS vfs_jobs;
DROP TYPE IF EXISTS job_status;
DROP TYPE IF EXISTS job_kind;
