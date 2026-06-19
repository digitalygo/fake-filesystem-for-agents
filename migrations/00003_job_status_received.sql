-- +goose Up
ALTER TYPE job_status ADD VALUE IF NOT EXISTS 'received';

-- +goose Down
-- Down migration not possible: PostgreSQL does not support removing values
-- from enum types. The 'received' value is harmless if unused.
