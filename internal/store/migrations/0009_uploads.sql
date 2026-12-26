-- Resumable upload sessions (docs/SPEC-uploads.md). A session owns its blob
-- until it finishes; the finished row stays for a while so that a client that
-- lost the response gets the same answer again.
CREATE TABLE uploads (
    id             TEXT    PRIMARY KEY,
    path           TEXT    NOT NULL,
    size           INTEGER NOT NULL CHECK (size >= 0),
    part_size      INTEGER NOT NULL CHECK (part_size > 0),
    blob_id        TEXT    NOT NULL UNIQUE,
    token          TEXT    NOT NULL,           -- the backend's name of the unfinished blob
    request        TEXT    NOT NULL,           -- JSON: metadata and preconditions
    client_ref     TEXT    NOT NULL DEFAULT '',
    received_parts INTEGER NOT NULL DEFAULT 0,
    received_bytes INTEGER NOT NULL DEFAULT 0,
    hash_state     BLOB    NOT NULL,           -- SHA-256 over the received bytes
    sniff          BLOB    NOT NULL,           -- first bytes, for the content type
    created_by_key TEXT,
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL,
    completed_at   INTEGER,
    result         TEXT                        -- JSON: the response of the completion
) STRICT;

CREATE INDEX uploads_expires_at ON uploads (expires_at);

CREATE TABLE upload_parts (
    upload_id TEXT    NOT NULL,
    number    INTEGER NOT NULL,
    size      INTEGER NOT NULL,
    token     TEXT    NOT NULL,                -- the backend's receipt (ETag)
    PRIMARY KEY (upload_id, number)
) STRICT, WITHOUT ROWID;
