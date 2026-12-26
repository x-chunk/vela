-- modified_at is when the content of a file changed from the client's point
-- of view (docs/SPEC-modified-at.md). Rows written before this migration take
-- the best available estimate. Symlinks have no content; their column repeats
-- updated_at and readers use the target's.
ALTER TABLE objects ADD COLUMN modified_at INTEGER NOT NULL DEFAULT 0;
UPDATE objects SET modified_at = updated_at;

ALTER TABLE trash ADD COLUMN modified_at INTEGER NOT NULL DEFAULT 0;
UPDATE trash SET modified_at = updated_at;

ALTER TABLE versions ADD COLUMN modified_at INTEGER NOT NULL DEFAULT 0;
UPDATE versions SET modified_at = replaced_at;
