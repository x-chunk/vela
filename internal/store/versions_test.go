package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
)

func insertVersions(t *testing.T, s *Store, vs ...domain.Version) {
	t.Helper()
	err := s.Update(context.Background(), func(tx *Tx) error {
		for _, v := range vs {
			if err := tx.InsertVersion(context.Background(), v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newVersion(o domain.Object, at time.Time) domain.Version {
	return domain.Version{ID: gen.New(), ObjectID: o.ID, BlobID: gen.New(), Size: 7, SHA256: "ab", ContentType: "text/plain", ModifiedAt: t0.Add(-time.Hour), ReplacedAt: at, ReplacedBy: "k1"}
}

func versionIDs(vs []domain.Version) []string {
	out := []string{}
	for _, v := range vs {
		out = append(out, v.ID)
	}
	return out
}

func TestVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	a, b := newObject("a.txt", api.Public), newObject("b.txt", api.Public)
	insert(t, s, a, b)
	// The first three are replaced within one millisecond: only the sequence
	// can order them.
	v1, v2, v3 := newVersion(a, t0), newVersion(a, t0), newVersion(a, t0)
	other := newVersion(b, t0.Add(time.Hour))
	insertVersions(t, s, v1, v2, v3, other)

	all, err := s.ListVersions(ctx, a.ID, 0, 0)
	if err != nil || len(all) != 3 || all[0].ID != v3.ID || all[2].ID != v1.ID {
		t.Fatalf("list = %v, %v", versionIDs(all), err)
	}
	if got := all[2]; got.BlobID != v1.BlobID || got.Size != 7 || got.SHA256 != "ab" || !got.ReplacedAt.Equal(t0) || !got.ModifiedAt.Equal(t0.Add(-time.Hour)) || got.ReplacedBy != "k1" {
		t.Errorf("round trip = %+v", got)
	}
	page, err := s.ListVersions(ctx, a.ID, all[0].Seq, 1)
	if err != nil || len(page) != 1 || page[0].ID != v2.ID {
		t.Errorf("page = %v, %v", versionIDs(page), err)
	}
	excess, err := s.ExcessVersions(ctx, a.ID, 1)
	if err != nil || len(excess) != 2 || excess[0].ID != v2.ID || excess[1].ID != v1.ID {
		t.Errorf("excess = %v, %v", versionIDs(excess), err)
	}
	old, err := s.VersionsReplacedBefore(ctx, t0.Add(time.Minute), 2)
	if err != nil || len(old) != 2 || old[0].ID != v1.ID {
		t.Errorf("old = %v, %v", versionIDs(old), err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { return tx.DeleteVersion(ctx, v1.ID) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VersionByID(ctx, v1.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("deleted version: %v", err)
	}
	if err := s.Update(ctx, func(tx *Tx) error { return tx.DeleteVersion(ctx, v1.ID) }); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

// TestEveryBlobTableIsAnOwner fails when a migration adds a table with a
// blob_id column that BlobReferenced and BlobRefs do not know: the collector
// would delete its blobs, and backups and migrations would leave them out.
func TestEveryBlobTableIsAnOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	rows, err := s.r.QueryContext(ctx, `SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type = 'table' AND c.name = 'blob_id' AND m.name <> 'blob_gc' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	known := map[string]bool{}
	for _, o := range blobOwners {
		known[o.table] = true
	}
	found := 0
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		found++
		if !known[table] {
			t.Errorf("table %s refers to blobs but is missing from blobOwners", table)
		}
	}
	if err := rows.Err(); err != nil || found != len(blobOwners) {
		t.Errorf("found %d blob tables, %d owners, %v", found, len(blobOwners), err)
	}
}

func TestBlobReferences(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTest(t)
	live, trashed := newObject("live.txt", api.Public), newObject("gone.txt", api.Private)
	insert(t, s, live, trashed)
	trashObject(t, s, trashed)
	insert(t, s, newSymlink("link", live, api.Public))
	v, vt := newVersion(live, t0), newVersion(trashed, t0)
	insertVersions(t, s, v, vt)

	want := map[string]string{
		live.BlobID:    "live.txt",
		trashed.BlobID: "gone.txt (in the trash)",
		v.BlobID:       "live.txt (version " + v.ID + ")",
		vt.BlobID:      "gone.txt (version " + vt.ID + ")",
	}
	refs, err := s.BlobRefs(ctx)
	if err != nil || len(refs) != len(want) {
		t.Fatalf("refs = %+v, %v", refs, err)
	}
	for _, r := range refs {
		if want[r.BlobID] != r.Label || r.Size == 0 || r.SHA256 == "" {
			t.Errorf("ref = %+v; want label %q", r, want[r.BlobID])
		}
		if used, err := s.BlobReferenced(ctx, r.BlobID); err != nil || !used {
			t.Errorf("%s not referenced: %v", r.Label, err)
		}
	}
	if used, err := s.BlobReferenced(ctx, gen.New()); err != nil || used {
		t.Errorf("unknown blob referenced: %v, %v", used, err)
	}
	if n, err := s.CountObjects(ctx); err != nil || n != 3 {
		t.Errorf("objects = %d, %v", n, err)
	}
}
