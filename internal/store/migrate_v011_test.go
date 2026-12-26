package store

import (
	"context"
	"path/filepath"
	"testing"

	"go.xchunk.org/vela/internal/domain"
)

// v011Schema is the schema version of v0.11.1.
const v011Schema = 6

// openV011 returns a database as v0.11.1 leaves it: a file, a symlink, a
// trashed file, a signed link and a queued blob.
func openV011(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "vela.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	migrateTo(t, s, v011Schema)
	for _, q := range []string{
		`INSERT INTO objects (id, path, kind, blob_id, size, sha256, content_type, disposition, visibility, title, description, tags, created_at, updated_at, expires_at, revision)
		 VALUES ('o1', 'docs/a.pdf', 'file', 'b1', 3, 'aa', 'application/pdf', 'attachment', 'public', 'T', 'D', '["x"]', 1000, 2345, 9000000000000, 4)`,
		`INSERT INTO objects (id, path, kind, target_id, size, sha256, content_type, visibility, created_at, updated_at)
		 VALUES ('l1', 'docs/link', 'symlink', 'o1', 0, '', '', 'public', 1000, 3000)`,
		`INSERT INTO trash (id, object_id, original_path, blob_id, size, sha256, content_type, disposition, visibility, title, description, tags, created_at, updated_at, revision, deleted_at, deleted_by_key, seq)
		 VALUES ('e1', 'o2', 'docs/old.txt', 'b2', 1, 'bb', 'text/plain', 'inline', 'private', '', '', '[]', 1000, 2222, 1, 5000, 'k1', 1)`,
		`UPDATE counters SET value = 1 WHERE name = 'trash'`,
		`INSERT INTO signing_keys (id, secret, created_at) VALUES ('s1', x'00', 1)`,
		`INSERT INTO links (id, object_id, signing_key_id, filename, created_at, expires_at) VALUES ('k1', 'o1', 's1', 'a.pdf', 1, 2)`,
		// A user's own file under the name that directories use since then.
		`INSERT INTO objects (id, path, kind, blob_id, size, sha256, content_type, visibility, created_at, updated_at)
		 VALUES ('o3', 'docs/.velakeep', 'file', 'b4', 0, 'cc', 'text/plain', 'public', 1000, 1000)`,
		`INSERT INTO blob_gc (blob_id, not_before) VALUES ('b3', 9)`,
	} {
		if _, err := s.w.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestMigrateFromV011(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openV011(t)
	from, to, err := s.Migrate(ctx)
	if err != nil || from != v011Schema || to <= from {
		t.Fatalf("Migrate = %d, %d, %v", from, to, err)
	}
	var check string
	if err := s.w.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check = %q, %v", check, err)
	}
	o, err := s.ObjectByPath(ctx, "docs/a.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if o.ID != "o1" || o.BlobID != "b1" || o.Size != 3 || o.Title != "T" || len(o.Tags) != 1 || o.Revision != 4 ||
		o.CreatedAt.UnixMilli() != 1000 || o.UpdatedAt.UnixMilli() != 2345 || o.ExpiresAt == nil {
		t.Errorf("migrated object = %+v", o)
	}
	link, err := s.ObjectByPath(ctx, "docs/link")
	if err != nil || !link.IsSymlink() || !link.Target.Live() || link.SHA256 != "aa" {
		t.Errorf("migrated symlink = %+v, %v", link, err)
	}
	e, err := s.TrashByID(ctx, "e1")
	if err != nil || e.Object.ID != "o2" || e.Object.BlobID != "b2" || e.Seq != 1 {
		t.Errorf("migrated trash entry = %+v, %v", e, err)
	}
	if _, err := s.LinkByID(ctx, "k1"); err != nil {
		t.Errorf("signed link lost: %v", err)
	}
	// The best estimate of when old content changed is updated_at.
	if o.ModifiedAt.UnixMilli() != 2345 || e.Object.ModifiedAt.UnixMilli() != 2222 || link.ModifiedAt.UnixMilli() != 2345 {
		t.Errorf("modified_at = %s, %s, %s", o.ModifiedAt, e.Object.ModifiedAt, link.ModifiedAt)
	}
	refs, err := s.BlobRefs(ctx)
	if err != nil || len(refs) != 3 {
		t.Errorf("blob references = %+v, %v", refs, err)
	}
	if keep, err := s.ObjectByPath(ctx, "docs/.velakeep"); err != nil || keep.Placeholder {
		t.Errorf("user file .velakeep = %+v, %v", keep, err)
	}
	if n, err := s.CountObjects(ctx); err != nil || n != 4 {
		t.Errorf("objects = %d, %v", n, err)
	}
	// Files that existed before the upgrade start with an empty history and
	// can get one.
	if vs, err := s.ListVersions(ctx, "o1", 0, 0); err != nil || len(vs) != 0 {
		t.Errorf("versions = %v, %v", vs, err)
	}
	insertVersions(t, s, newVersion(domain.Object{ID: "o1"}, t0))
}
