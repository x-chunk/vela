package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
)

// maxEditAttempts bounds how often an edit without If-Match is reapplied
// after another write changed the file between reading and storing it.
const maxEditAttempts = 3

// errEditStale aborts the transaction of an edit whose file changed after
// its content was read.
var errEditStale = errors.New("edited object changed")

// EditText applies exact text replacements to a stored file
// (PATCH /api/v1/content/{path}, docs/SPEC-edits.md). The file keeps its
// ID, links and metadata, including its content type; only the content,
// size, checksum, update time and revision change. ifMatch, when non-zero,
// must equal the current revision. Without it, an edit that races with
// another write is reapplied to the new content: each old_text must still
// match exactly, which keeps a retry from landing somewhere unintended.
func (s *Service) EditText(ctx context.Context, p Principal, path string, req api.TextEditRequest, ifMatch int64) (api.TextEditResponse, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return api.TextEditResponse{}, err
	}
	if err := req.Validate(); err != nil {
		return api.TextEditResponse{}, invalidf("%s", err)
	}
	for attempt := 1; ; attempt++ {
		res, err := s.editOnce(ctx, p, path, req, ifMatch)
		if !errors.Is(err, errEditStale) {
			return res, err
		}
		if attempt == maxEditAttempts {
			return api.TextEditResponse{}, newErr(ErrConflict, nil,
				"the file keeps changing; read it again and retry the edit")
		}
	}
}

// editOnce performs one attempt of EditText. It returns errEditStale when
// the file changed after it was read and the caller may try again.
func (s *Service) editOnce(ctx context.Context, p Principal, path string, req api.TextEditRequest, ifMatch int64) (api.TextEditResponse, error) {
	o, err := s.objectFor(ctx, p, api.ScopeRW, path)
	if err != nil {
		return api.TextEditResponse{}, err
	}
	if o.IsSymlink() {
		return api.TextEditResponse{}, isSymlinkError(o.Path)
	}
	if ifMatch != 0 && ifMatch != o.Revision {
		return api.TextEditResponse{}, revisionMismatch(o.Revision)
	}
	// The whole file is held in memory, so the limit is checked before
	// anything is read.
	if o.Size > s.opts.MaxCreate {
		return api.TextEditResponse{}, newErr(ErrTooLarge, map[string]any{"limit_bytes": s.opts.MaxCreate},
			"%s is %d bytes; text edits are limited to %d bytes", o.Path, o.Size, s.opts.MaxCreate)
	}
	src, err := s.readBlob(ctx, o)
	if err != nil {
		return api.TextEditResponse{}, err
	}
	if !isEditableText(src) {
		return api.TextEditResponse{}, newErr(ErrNotText, nil,
			"%s is not UTF-8 text without NUL bytes and cannot be edited as text", o.Path)
	}
	out, results, err := applyEdits(src, req.Edits)
	if err != nil {
		return api.TextEditResponse{}, err
	}
	if int64(len(out)) > s.opts.MaxCreate {
		return api.TextEditResponse{}, newErr(ErrTooLarge, map[string]any{"limit_bytes": s.opts.MaxCreate},
			"the edited content is %d bytes; text edits are limited to %d bytes", len(out), s.opts.MaxCreate)
	}
	now := s.now()
	if bytes.Equal(out, src) {
		return api.TextEditResponse{Object: s.objectDTO(o, p.Prefix, now), Edits: results}, nil
	}
	b, err := s.writeBlob(ctx, bytes.NewReader(out), s.opts.MaxCreate, "")
	if err != nil {
		return api.TextEditResponse{}, err
	}
	var current int64
	result := o
	err = s.store.Update(ctx, func(w Writer) error {
		cur, err := w.ObjectByPath(ctx, o.Path)
		switch {
		case isNotFound(err):
			return errEditStale
		case err != nil:
			return err
		case cur.ID != o.ID || cur.BlobID != o.BlobID || cur.Revision != o.Revision:
			current = cur.Revision
			return errEditStale
		}
		// The old content is deleted later, not now: see gc.go.
		if err := s.queueBlob(ctx, w, cur.BlobID, now); err != nil {
			return err
		}
		cur.BlobID, cur.Size, cur.SHA256 = b.id, b.size, b.sha256
		cur.UpdatedAt = now
		cur.Revision++
		result = cur
		return w.UpdateObject(ctx, cur)
	})
	if err != nil {
		// The new blob was never referenced by a committed row.
		s.deleteBlob(b.id)
		if errors.Is(err, errEditStale) && ifMatch != 0 {
			if current == 0 {
				return api.TextEditResponse{}, notFoundf("object not found: %s", o.Path)
			}
			return api.TextEditResponse{}, revisionMismatch(current)
		}
		return api.TextEditResponse{}, err
	}
	return api.TextEditResponse{Object: s.objectDTO(result, p.Prefix, now), Changed: true, Edits: results}, nil
}

// readBlob reads the complete content of a file that the caller has already
// checked against the edit limit.
func (s *Service) readBlob(ctx context.Context, o domain.Object) ([]byte, error) {
	// S3 rejects any range on an empty object (see sniffBlob).
	if o.Size == 0 {
		return nil, nil
	}
	f, err := s.blobs.Open(ctx, o.BlobID, 0, o.Size)
	if err != nil {
		return nil, fmt.Errorf("open content of %s: %w", o.ID, err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, o.Size+1))
	if err != nil {
		return nil, fmt.Errorf("read content of %s: %w", o.ID, err)
	}
	if int64(len(b)) != o.Size {
		return nil, fmt.Errorf("content of %s is %d bytes, metadata says %d", o.ID, len(b), o.Size)
	}
	return b, nil
}

// revisionMismatch is the If-Match failure shared with uploads.
func revisionMismatch(current int64) error {
	return newErr(ErrPreconditionFailed, map[string]any{"current_revision": current},
		"revision mismatch: object is at revision %d", current)
}
