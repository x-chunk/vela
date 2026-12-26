package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go.xchunk.org/vela/internal/domain"
)

// blobOwners is the single list of the tables whose rows keep a blob alive.
// Garbage collection, orphan discovery, backups and backend migration all
// decide through it (BlobReferenced and BlobRefs), because a table missing
// from any of them would mean lost content. A new table that refers to blobs
// must be added here.
var blobOwners = []struct {
	table string
	// label describes the owner of a blob in maintenance reports.
	label string
	// pending, when set, is the condition under which rows of the table own
	// a blob that is still being assembled: it must not be collected, but it
	// is no content yet, so copies of the store do not need it.
	pending string
}{
	{table: "objects", label: `path`},
	{table: "trash", label: `original_path || ' (in the trash)'`},
	// A finished upload has handed its blob over to an object.
	{table: "uploads", pending: `completed_at IS NULL`},
	{table: "versions", label: `COALESCE((SELECT path FROM objects o WHERE o.id = object_id),
		(SELECT original_path FROM trash x WHERE x.object_id = versions.object_id), object_id) || ' (version ' || id || ')'`},
}

// BlobReferenced reports whether any row owns blobID. Symlinks have a NULL
// blob_id, which never equals anything.
func (q reads) BlobReferenced(ctx context.Context, blobID string) (bool, error) {
	parts := make([]string, len(blobOwners))
	args := make([]any, len(blobOwners))
	for i, o := range blobOwners {
		parts[i] = `SELECT 1 FROM ` + o.table + ` WHERE blob_id = ?`
		if o.pending != "" {
			parts[i] += ` AND ` + o.pending
		}
		args[i] = blobID
	}
	var one int
	err := q.db.QueryRowContext(ctx, strings.Join(parts, ` UNION ALL `)+` LIMIT 1`, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check blob reference: %w", err)
	}
	return true, nil
}

// BlobRefs lists every blob a complete copy of the store must contain, with
// its expected size and digest.
func (q reads) BlobRefs(ctx context.Context) ([]domain.BlobRef, error) {
	var parts []string
	for _, o := range blobOwners {
		if o.pending == "" {
			parts = append(parts, `SELECT blob_id, size, sha256, `+o.label+` FROM `+o.table+` WHERE blob_id IS NOT NULL`)
		}
	}
	rows, err := q.db.QueryContext(ctx, strings.Join(parts, ` UNION ALL `))
	if err != nil {
		return nil, fmt.Errorf("list blob references: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.BlobRef
	for rows.Next() {
		var r domain.BlobRef
		if err := rows.Scan(&r.BlobID, &r.Size, &r.SHA256, &r.Label); err != nil {
			return nil, fmt.Errorf("list blob references: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountObjects counts live and trashed objects, symlinks included and
// placeholders of directories left out.
func (q reads) CountObjects(ctx context.Context) (int, error) {
	var n int
	err := q.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM objects WHERE placeholder = 0) + (SELECT COUNT(*) FROM trash WHERE placeholder = 0)`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count objects: %w", err)
	}
	return n, nil
}
