-- A placeholder is the empty object that keeps an explicitly created
-- directory alive (docs/SPEC-folders.md). The flag, and not the name, makes it
-- one: a user's own file that happens to be called .velakeep has always been
-- an ordinary file and stays visible.
ALTER TABLE objects ADD COLUMN placeholder INTEGER NOT NULL DEFAULT 0 CHECK (placeholder IN (0, 1));
ALTER TABLE trash ADD COLUMN placeholder INTEGER NOT NULL DEFAULT 0 CHECK (placeholder IN (0, 1));
