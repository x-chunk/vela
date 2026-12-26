-- Previous contents of files (docs/SPEC-versions.md). A version owns its blob
-- the way an object or a trash entry does, and belongs to the object by ID,
-- so it needs no update when the file is renamed, trashed or restored. There
-- is no foreign key: object_id may refer to a row of objects or of trash, and
-- the service deletes the versions together with whichever row goes last.
-- seq numbers versions strictly in the order they were replaced.
CREATE TABLE versions (
    id              TEXT    PRIMARY KEY,
    object_id       TEXT    NOT NULL,
    blob_id         TEXT    NOT NULL UNIQUE,
    size            INTEGER NOT NULL CHECK (size >= 0),
    sha256          TEXT    NOT NULL,
    content_type    TEXT    NOT NULL,
    replaced_at     INTEGER NOT NULL,
    replaced_by_key TEXT,
    seq             INTEGER NOT NULL UNIQUE
) STRICT;

CREATE INDEX versions_object ON versions (object_id, seq);
CREATE INDEX versions_replaced_at ON versions (replaced_at);

INSERT INTO counters (name, value) VALUES ('versions', 0);
