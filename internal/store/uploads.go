package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/domain"
)

const uploadCols = `id, path, size, part_size, blob_id, token, request, client_ref, received_parts, received_bytes,
	hash_state, sniff, created_by_key, created_at, expires_at, completed_at, result`

// insertUpload inserts the columns of uploadCols.
var insertUpload = `INSERT INTO uploads (` + uploadCols + `) VALUES (` + marks(strings.Count(uploadCols, ",")+1) + `)` // #nosec G202 -- column names and placeholders only

func scanUpload(sc scanner) (domain.Upload, error) {
	var (
		u                domain.Upload
		request          string
		by, result       sql.NullString
		created, expires int64
		completed        sql.NullInt64
	)
	err := sc.Scan(&u.ID, &u.Path, &u.Size, &u.PartSize, &u.BlobID, &u.Token, &request, &u.ClientRef, &u.ReceivedParts, &u.ReceivedBytes,
		&u.HashState, &u.Sniff, &by, &created, &expires, &completed, &result)
	if err != nil {
		return domain.Upload{}, mapErr(err)
	}
	u.Request, u.CreatedBy = []byte(request), by.String
	u.CreatedAt, u.ExpiresAt, u.CompletedAt = fromMS(created), fromMS(expires), fromNullMS(completed)
	if result.Valid {
		u.Result = []byte(result.String)
	}
	return u, nil
}

func (q reads) queryUploads(ctx context.Context, query string, args ...any) ([]domain.Upload, error) {
	rows, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query uploads: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UploadByID returns an upload session or domain.ErrNotFound.
func (q reads) UploadByID(ctx context.Context, id string) (domain.Upload, error) {
	return scanUpload(q.db.QueryRowContext(ctx, `SELECT `+uploadCols+` FROM uploads WHERE id = ?`, id))
}

// OpenUploads returns the unfinished sessions, oldest first: those for path
// if it is set, and those below the prefix within ("" for all).
func (q reads) OpenUploads(ctx context.Context, within, path string) ([]domain.Upload, error) {
	query := `SELECT ` + uploadCols + ` FROM uploads WHERE completed_at IS NULL`
	var args []any
	if path != "" {
		query += ` AND path = ?`
		args = append(args, path)
	}
	if within != "" {
		query += ` AND path >= ? AND path < ?`
		args = append(args, within, prefixUpper(within))
	}
	return q.queryUploads(ctx, query+` ORDER BY created_at, id`, args...)
}

// CountOpenUploads counts the unfinished sessions, expired ones included,
// because they occupy storage until they are cleaned up.
func (q reads) CountOpenUploads(ctx context.Context) (int, error) {
	var n int
	if err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE completed_at IS NULL`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count uploads: %w", err)
	}
	return n, nil
}

// ExpiredUploads returns up to limit sessions, finished or not, whose
// expires_at is before now.
func (q reads) ExpiredUploads(ctx context.Context, now time.Time, limit int) ([]domain.Upload, error) {
	return q.queryUploads(ctx, `SELECT `+uploadCols+` FROM uploads WHERE expires_at < ? ORDER BY expires_at LIMIT ?`, ms(now), limit)
}

// UploadParts returns the stored parts of a session in order.
func (q reads) UploadParts(ctx context.Context, id string) ([]content.Part, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT number, size, token FROM upload_parts WHERE upload_id = ? ORDER BY number`, id)
	if err != nil {
		return nil, fmt.Errorf("query upload parts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []content.Part
	for rows.Next() {
		var p content.Part
		if err := rows.Scan(&p.Number, &p.Size, &p.Token); err != nil {
			return nil, fmt.Errorf("query upload parts: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// InsertUpload adds a session.
func (t *Tx) InsertUpload(ctx context.Context, u domain.Upload) error {
	var by sql.NullString
	if u.CreatedBy != "" {
		by = sql.NullString{String: u.CreatedBy, Valid: true}
	}
	var result sql.NullString
	if u.Result != nil {
		result = sql.NullString{String: string(u.Result), Valid: true}
	}
	sniff := u.Sniff
	if sniff == nil {
		sniff = []byte{}
	}
	_, err := t.tx.ExecContext(ctx, insertUpload, u.ID, u.Path, u.Size, u.PartSize, u.BlobID, u.Token, string(u.Request), u.ClientRef,
		u.ReceivedParts, u.ReceivedBytes, u.HashState, sniff, by, ms(u.CreatedAt), ms(u.ExpiresAt), nullMS(u.CompletedAt), result)
	if err != nil {
		return fmt.Errorf("insert upload: %w", mapErr(err))
	}
	return nil
}

// AdvanceUpload records that part, the next one in order, is stored, with
// the progress, hash state and expiry of u. It returns domain.ErrNotFound if
// the session is gone, finished, or not waiting for this part.
func (t *Tx) AdvanceUpload(ctx context.Context, u domain.Upload, part content.Part) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE uploads SET received_parts = ?, received_bytes = ?, hash_state = ?, sniff = ?, expires_at = ?
		WHERE id = ? AND received_parts = ? AND completed_at IS NULL`,
		part.Number, u.ReceivedBytes, u.HashState, u.Sniff, ms(u.ExpiresAt), u.ID, part.Number-1)
	if err != nil {
		return fmt.Errorf("advance upload: %w", err)
	}
	if err := expectOne(res, "advance upload"); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO upload_parts (upload_id, number, size, token) VALUES (?, ?, ?, ?)`,
		u.ID, part.Number, part.Size, part.Token); err != nil {
		return fmt.Errorf("record upload part: %w", mapErr(err))
	}
	return nil
}

// FinishUpload marks a session as finished with its result and drops the
// part receipts. It returns domain.ErrNotFound if it is gone or finished.
func (t *Tx) FinishUpload(ctx context.Context, id string, result []byte, at, expires time.Time) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE uploads SET completed_at = ?, result = ?, expires_at = ? WHERE id = ? AND completed_at IS NULL`,
		ms(at), string(result), ms(expires), id)
	if err != nil {
		return fmt.Errorf("finish upload: %w", err)
	}
	if err := expectOne(res, "finish upload"); err != nil {
		return err
	}
	return t.deleteUploadParts(ctx, id)
}

// DeleteUpload removes a session and its part receipts.
func (t *Tx) DeleteUpload(ctx context.Context, id string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete upload: %w", err)
	}
	if err := expectOne(res, "delete upload"); err != nil {
		return err
	}
	return t.deleteUploadParts(ctx, id)
}

func (t *Tx) deleteUploadParts(ctx context.Context, id string) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM upload_parts WHERE upload_id = ?`, id); err != nil {
		return fmt.Errorf("delete upload parts: %w", err)
	}
	return nil
}
