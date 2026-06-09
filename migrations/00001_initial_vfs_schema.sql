-- +goose Up
CREATE EXTENSION IF NOT EXISTS ltree;

CREATE TABLE vfs_blobs (
    blob_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    storage_key TEXT NOT NULL,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    checksum_sha256 BYTEA,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE vfs_nodes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    parent_id UUID REFERENCES vfs_nodes(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    absolute_path TEXT NOT NULL,
    path_tree LTREE NOT NULL,
    node_kind TEXT NOT NULL DEFAULT 'file',
    content_text TEXT NOT NULL DEFAULT '',
    blob_id UUID REFERENCES vfs_blobs(blob_id) ON DELETE SET NULL,
    size_bytes BIGINT NOT NULL DEFAULT 0,
    mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    checksum_sha256 BYTEA,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT chk_vfs_nodes_node_kind CHECK (node_kind IN ('file', 'directory'))
);

CREATE UNIQUE INDEX idx_vfs_nodes_absolute_path ON vfs_nodes(absolute_path);
CREATE UNIQUE INDEX idx_vfs_nodes_path_tree ON vfs_nodes(path_tree);
CREATE INDEX idx_vfs_nodes_path_tree_gist ON vfs_nodes USING GIST(path_tree gist_ltree_ops);

INSERT INTO vfs_nodes (id, parent_id, name, absolute_path, path_tree, node_kind)
VALUES (gen_random_uuid(), NULL, '', '/', 'root', 'directory');

-- +goose Down
DROP TABLE IF EXISTS vfs_nodes;
DROP TABLE IF EXISTS vfs_blobs;
DROP EXTENSION IF EXISTS ltree;
