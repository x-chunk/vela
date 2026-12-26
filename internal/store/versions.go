package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"go.xchunk.org/vela/internal/domain"
)

const versionCols = `id, object_id, blob_id, size, sha256, content_type, modified_at, replaced_at, replaced_by_key, seq`

func scanVersion(sc scanner) (domain.Version, error) {
	var (
		v          domain.Version
		modifiedAt int64
		replacedAt int64
		replacedBy sql.NullString
	)
	err := sc.Scan(&v.ID, &v.ObjectID, &v.BlobID, &v.Size, &v.SHA256, &v.ContentType, &modifiedAt, &replacedAt, &replacedBy, &v.Seq)
	if err != nil {
		return domain.Version{}, mapErr(err)
	}
	v.ModifiedAt, v.ReplacedAt, v.ReplacedBy = fromMS(modifiedAt), fromMS(replacedAt), replacedBy.String
	return v, nil
}

func (q reads) queryVersions(ctx context.Context, query string, args ...any) ([]domain.Version, error) {
	rows, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query versions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Version
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// VersionByID returns a version or domain.ErrNotFound.
func (q reads) VersionByID(ctx context.Context, id string) (domain.Version, error) {
	return scanVersion(q.db.QueryRowContext(ctx, `SELECT `+versionCols+` FROM versions WHERE id = ?`, id))
}

// ListVersions returns the versions of an object, newest first. beforeSeq is
// the exclusive cursor (0 starts at the newest) and limit 0 means no limit.
func (q reads) ListVersions(ctx context.Context, objectID string, beforeSeq int64, limit int) ([]domain.Version, error) {
	query := `SELECT ` + versionCols + ` FROM versions WHERE object_id = ?`
	args := []any{objectID}
	if beforeSeq > 0 {
		query += ` AND seq < ?`
		args = append(args, beforeSeq)
	}
	query += ` ORDER BY seq DESC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	return q.queryVersions(ctx, query, args...)
}

// ExcessVersions returns the versions of an object beyond its newest keep.
func (q reads) ExcessVersions(ctx context.Context, objectID string, keep int) ([]domain.Version, error) {
	return q.queryVersions(ctx, `SELECT `+versionCols+` FROM versions WHERE object_id = ?
		ORDER BY seq DESC LIMIT -1 OFFSET ?`, objectID, keep)
}

// VersionsReplacedBefore returns up to limit versions replaced before
// cutoff, oldest first.
func (q reads) VersionsReplacedBefore(ctx context.Context, cutoff time.Time, limit int) ([]domain.Version, error) {
	return q.queryVersions(ctx, `SELECT `+versionCols+` FROM versions WHERE replaced_at < ?
		ORDER BY replaced_at, seq LIMIT ?`, ms(cutoff), limit)
}

// InsertVersion adds a version and numbers it after every existing one.
func (t *Tx) InsertVersion(ctx context.Context, v domain.Version) error {
	seq, err := t.nextCounter(ctx, "versions")
	if err != nil {
		return fmt.Errorf("number version: %w", err)
	}
	var by sql.NullString
	if v.ReplacedBy != "" {
		by = sql.NullString{String: v.ReplacedBy, Valid: true}
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO versions (`+versionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		v.ID, v.ObjectID, v.BlobID, v.Size, v.SHA256, v.ContentType, ms(v.ModifiedAt), ms(v.ReplacedAt), by, seq)
	if err != nil {
		return fmt.Errorf("insert version: %w", mapErr(err))
	}
	return nil
}

// DeleteVersion removes a version row; its blob is the caller's to queue.
func (t *Tx) DeleteVersion(ctx context.Context, id string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM versions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete version: %w", err)
	}
	return expectOne(res, "delete version")
}
