-- +goose Up
CREATE TABLE transfers (
    camera_serial TEXT NOT NULL,
    dedup_key TEXT NOT NULL,
    camera_name TEXT NOT NULL,
    filename TEXT NOT NULL,
    byte_size INTEGER NOT NULL,
    capture_unix INTEGER NOT NULL,
    sha256 TEXT NOT NULL DEFAULT '',
    local_path TEXT NOT NULL,
    uploaded_at INTEGER NOT NULL,
    PRIMARY KEY (camera_serial, dedup_key)
) WITHOUT ROWID;
CREATE INDEX idx_transfers_name_size ON transfers(camera_name, filename, byte_size);
CREATE INDEX idx_transfers_recent ON transfers(camera_name, uploaded_at DESC);

CREATE TABLE dir_files (
    camera_name TEXT NOT NULL,
    rel_path TEXT NOT NULL,
    filename TEXT NOT NULL,
    byte_size INTEGER NOT NULL,
    PRIMARY KEY (camera_name, rel_path)
) WITHOUT ROWID;
CREATE INDEX idx_dir_files_name_size ON dir_files(camera_name, filename, byte_size);

CREATE TABLE camera_state (
    camera_name TEXT PRIMARY KEY,
    camera_serial TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    last_seen_at INTEGER,
    last_batch_json TEXT NOT NULL DEFAULT '{}',
    updated_at INTEGER NOT NULL
);

CREATE TABLE object_cache (
    camera_serial TEXT NOT NULL,
    handle INTEGER NOT NULL,
    size INTEGER NOT NULL,
    format INTEGER NOT NULL,
    protection INTEGER NOT NULL,
    assoc_type INTEGER NOT NULL,
    parent INTEGER NOT NULL,
    filename TEXT NOT NULL,
    capture_raw TEXT NOT NULL,
    PRIMARY KEY (camera_serial, handle)
) WITHOUT ROWID;

-- +goose Down
DROP TABLE IF EXISTS object_cache;
DROP TABLE IF EXISTS camera_state;
DROP TABLE IF EXISTS dir_files;
DROP TABLE IF EXISTS transfers;
