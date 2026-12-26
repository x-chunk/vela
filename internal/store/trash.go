package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"go.xchunk.org/vela/internal/domain"
)

// trashObjectCols mirrors objectCols with the object ID and path renamed;
// trashExtraCols are the trash-specific columns.
const (
	trashObjectCols = `object_id, original_path, kind, target_id, blob_id, size, sha256, content_type, disposition, visibility,
	title, description, tags, created_at, updated_at, expires_at, revision, modified_at, placeholder`
	trashExtraCols = `id, deleted_at, deleted_by_key, seq`
	trashCols      = trashObjectCols + `, ` + trashExtraCols
)

// trashSelect selects trash entries as "x", resolving symlink targets like
// objectSelect.
var trashSelect = `SELECT ` + qualify(trashObjectCols, "x") + `, ` + targetCols + `, ` + qualify(trashExtraCols, "x") +
	` FROM trash x` + fmt.Sprintf(targetJoin, "x")

// insertTrash inserts the columns of trashCols.
var insertTrash = `INSERT INTO trash (` + trashCols + `) VALUES (` + marks(strings.Count(trashCols, ",")+1) + `)` // #nosec G202 -- column names and placeholders only

func scanTrash(sc scanner) (domain.TrashEntry, error) {
	var (
		e         domain.TrashEntry
		deletedAt int64
		deletedBy sql.NullString
	)
	o, err := scanObject(scannerFunc(func(dest ...any) error {
		return sc.Scan(append(dest, &e.ID, &deletedAt, &deletedBy, &e.Seq)...)
	}))
	if err != nil {
		return domain.TrashEntry{}, err
	}
	e.Object = o
	e.DeletedAt = fromMS(deletedAt)
	e.DeletedBy = deletedBy.String
	return e, nil
}

type scannerFunc func(dest ...any) error

func (f scannerFunc) Scan(dest ...any) error { return f(dest...) }

func (q reads) queryTrash(ctx context.Context, query string, args ...any) ([]domain.TrashEntry, error) {
	rows, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query trash: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.TrashEntry
	for rows.Next() {
		e, err := scanTrash(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// TrashByID returns a trash entry or domain.ErrNotFound.
func (q reads) TrashByID(ctx context.Context, id string) (domain.TrashEntry, error) {
	return scanTrash(q.db.QueryRowContext(ctx, trashSelect+` WHERE x.id = ?`, id))
}

// ListTrash returns trash entries newest first. Entry IDs are ULIDs, so
// ordering by ID orders by deletion time and gives a stable cursor.
func (q reads) ListTrash(ctx context.Context, tq domain.TrashQuery) ([]domain.TrashEntry, error) {
	var conds []string
	var args []any
	for _, p := range []string{tq.Prefix, tq.Within} {
		if p != "" {
			conds = append(conds, "x.original_path >= ? AND x.original_path < ?")
			args = append(args, p, prefixUpper(p))
		}
	}
	if tq.Path != "" {
		conds = append(conds, "x.original_path = ?")
		args = append(args, tq.Path)
	}
	if len(tq.Tags) > 0 {
		cond, tagArgs := tagFilterSQL("x", tq.Tags)
		conds = append(conds, cond)
		args = append(args, tagArgs...)
	}
	if !tq.IncludePlaceholders {
		conds = append(conds, "x.placeholder = 0")
	}
	if tq.BeforeSeq > 0 {
		conds = append(conds, "x.seq < ?")
		args = append(args, tq.BeforeSeq)
	}
	query := trashSelect
	if len(conds) > 0 {
		query += ` WHERE ` + strings.Join(conds, " AND ")
	}
	query += ` ORDER BY x.seq DESC`
	if tq.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, tq.Limit)
	}
	return q.queryTrash(ctx, query, args...)
}

// TrashDeletedBefore returns up to limit entries deleted before cutoff,
// oldest first.
func (q reads) TrashDeletedBefore(ctx context.Context, cutoff time.Time, within string, limit int) ([]domain.TrashEntry, error) {
	if within == "" {
		return q.queryTrash(ctx, trashSelect+` WHERE x.deleted_at < ? ORDER BY x.seq LIMIT ?`,
			ms(cutoff), limit)
	}
	return q.queryTrash(ctx, trashSelect+`
		WHERE x.deleted_at < ? AND x.original_path >= ? AND x.original_path < ? ORDER BY x.seq LIMIT ?`,
		ms(cutoff), within, prefixUpper(within), limit)
}

// InsertTrash adds a trash entry.
func (t *Tx) InsertTrash(ctx context.Context, e domain.TrashEntry) error {
	args, err := objectArgs(&e.Object)
	if err != nil {
		return err
	}
	var by sql.NullString
	if e.DeletedBy != "" {
		by = sql.NullString{String: e.DeletedBy, Valid: true}
	}
	seq, err := t.nextCounter(ctx, "trash")
	if err != nil {
		return fmt.Errorf("number trash entry: %w", err)
	}
	args = append(args, e.ID, ms(e.DeletedAt), by, seq)
	_, err = t.tx.ExecContext(ctx, insertTrash, args...)
	if err != nil {
		return fmt.Errorf("insert trash entry: %w", mapErr(err))
	}
	return nil
}

// nextCounter increments a named counter. The row is updated in the same
// transaction, which the single writer serializes, so the numbers are
// strictly increasing.
func (t *Tx) nextCounter(ctx context.Context, name string) (int64, error) {
	var n int64
	err := t.tx.QueryRowContext(ctx, `INSERT INTO counters (name, value) VALUES (?, 1)
		ON CONFLICT (name) DO UPDATE SET value = value + 1 RETURNING value`, name).Scan(&n)
	return n, err
}

// DeleteTrash removes a trash entry.
func (t *Tx) DeleteTrash(ctx context.Context, id string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM trash WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete trash entry: %w", err)
	}
	return expectOne(res, "delete trash entry")
}
