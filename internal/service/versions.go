package service

import (
	"context"
	"strconv"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
)

// Versions (docs/SPEC-versions.md) are the earlier contents of a file. Every
// path that replaces content goes through replaceContent, which keeps the old
// blob as a version instead of queuing it for deletion.
//
// A version belongs to its file by ID. It therefore survives renames, the
// trash and a restore without any bookkeeping, and dropVersions removes it
// together with the last row of the file. Only authenticated API requests
// reach versions: the public side, signed links and web sessions resolve
// objects, never versions.

// DefaultVersionRetention is how long a version is kept after it was
// replaced.
const DefaultVersionRetention = 14 * api.Day

// newContent describes the content that takes the place of a file's own.
type newContent struct {
	blobID      string
	size        int64
	sha256      string
	contentType string
	modifiedAt  time.Time
}

// replaceContent gives o new content inside a transaction: it updates the
// content fields, the update time and the revision, and hands the previous
// blob to the history or, when that is not kept, to the collector (never
// deleting it directly, see gc.go). Rewriting a file with the bytes it
// already has adds no version. The caller stores o.
//
// keep forces a version even while the history is disabled.
func (s *Service) replaceContent(ctx context.Context, w Writer, o *domain.Object, c newContent, by string, now time.Time, keep bool) error {
	same := o.SHA256 == c.sha256 && o.Size == c.size
	switch limit := s.opts.VersionLimit; {
	case same, limit == api.VersionsOff && !keep:
		if err := s.queueBlob(ctx, w, o.BlobID, now); err != nil {
			return err
		}
	default:
		err := w.InsertVersion(ctx, domain.Version{
			ID: s.ids.New(), ObjectID: o.ID, BlobID: o.BlobID, Size: o.Size, SHA256: o.SHA256,
			ContentType: o.ContentType, ModifiedAt: o.ModifiedAt, ReplacedAt: now, ReplacedBy: by,
		})
		if err != nil {
			return err
		}
		if limit > 0 {
			excess, err := w.ExcessVersions(ctx, o.ID, limit)
			if err != nil {
				return err
			}
			if err := s.dropVersions(ctx, w, excess, now); err != nil {
				return err
			}
		}
	}
	o.BlobID, o.Size, o.SHA256, o.ContentType = c.blobID, c.size, c.sha256, c.contentType
	o.ModifiedAt = c.modifiedAt
	o.UpdatedAt = now
	o.Revision++
	return nil
}

// dropVersions deletes versions for good and queues their blobs.
func (s *Service) dropVersions(ctx context.Context, w Writer, vs []domain.Version, now time.Time) error {
	for _, v := range vs {
		if err := w.DeleteVersion(ctx, v.ID); err != nil {
			return err
		}
		if err := s.queueBlob(ctx, w, v.BlobID, now); err != nil {
			return err
		}
	}
	return nil
}

// purgeFile releases everything that belongs to a file whose last row the
// transaction has deleted: its signed links, its versions and its blob.
func (s *Service) purgeFile(ctx context.Context, w Writer, o domain.Object, now time.Time) error {
	if _, err := w.DeleteLinksByObject(ctx, o.ID); err != nil {
		return err
	}
	if o.IsSymlink() {
		return nil // no content of its own
	}
	vs, err := w.ListVersions(ctx, o.ID, 0, 0)
	if err != nil {
		return err
	}
	if err := s.dropVersions(ctx, w, vs, now); err != nil {
		return err
	}
	return s.queueBlob(ctx, w, o.BlobID, now)
}

func (s *Service) versionDTO(v domain.Version, path string) api.Version {
	return api.Version{
		ID:          v.ID,
		ObjectID:    v.ObjectID,
		Path:        path,
		Size:        v.Size,
		SHA256:      v.SHA256,
		ContentType: v.ContentType,
		ModifiedAt:  v.ModifiedAt.UTC(),
		ReplacedAt:  v.ReplacedAt.UTC().Truncate(time.Second),
		PurgeAt:     v.ReplacedAt.Add(s.opts.VersionRetention).UTC().Truncate(time.Second),
	}
}

// VersionParams are the parameters of GET /api/v1/versions.
type VersionParams struct {
	Path   string
	Limit  int
	Cursor string
}

// versionedFile resolves the file whose history a request names by path.
func (s *Service) versionedFile(ctx context.Context, p Principal, need api.Scope, path string) (domain.Object, error) {
	o, err := s.objectFor(ctx, p, need, path)
	if err != nil {
		return domain.Object{}, err
	}
	if o.IsSymlink() {
		return domain.Object{}, newErr(ErrIsSymlink, map[string]any{"path": o.Path},
			"%s is a symlink; versions belong to the file it points at", o.Path)
	}
	return o, nil
}

// ListVersions lists the previous versions of a file, newest first.
func (s *Service) ListVersions(ctx context.Context, p Principal, vp VersionParams) (api.VersionList, error) {
	o, err := s.versionedFile(ctx, p, api.ScopeRW, vp.Path)
	if err != nil {
		return api.VersionList{}, err
	}
	limit := vp.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return api.VersionList{}, invalidf("limit must be between 1 and %d", MaxListLimit)
	}
	before, err := decodeSeqCursor(vp.Cursor)
	if err != nil {
		return api.VersionList{}, err
	}
	vs, err := s.store.ListVersions(ctx, o.ID, before, limit+1)
	if err != nil {
		return api.VersionList{}, err
	}
	out := api.VersionList{Path: o.Path, ObjectID: o.ID, Versions: make([]api.Version, 0, len(vs))}
	if len(vs) > limit {
		vs = vs[:limit]
		out.NextCursor = encodeCursor(strconv.FormatInt(vs[limit-1].Seq, 10))
	}
	for _, v := range vs {
		out.Versions = append(out.Versions, s.versionDTO(v, o.Path))
	}
	return out, nil
}

// versionFor loads a version and its live file as p may see them. The key
// prefix applies to the current path of the file, and a version outside it is
// reported as missing. So is a version of a trashed file: like the trashed
// content itself, it is reachable again once the file is restored.
func (s *Service) versionFor(ctx context.Context, r Reader, p Principal, id string) (domain.Version, domain.Object, error) {
	missing := notFoundf("version not found: %s", id)
	v, err := r.VersionByID(ctx, id)
	if isNotFound(err) {
		return v, domain.Object{}, missing
	}
	if err != nil {
		return v, domain.Object{}, err
	}
	o, err := r.ObjectByID(ctx, v.ObjectID)
	if isNotFound(err) || (err == nil && !api.IsWithin(o.Path, p.Prefix)) {
		return v, domain.Object{}, missing
	}
	return v, o, err
}

// StatVersion returns the metadata of one version.
func (s *Service) StatVersion(ctx context.Context, p Principal, id string) (api.Version, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return api.Version{}, err
	}
	v, o, err := s.versionFor(ctx, s.store, p, id)
	if err != nil {
		return api.Version{}, err
	}
	return s.versionDTO(v, o.Path), nil
}

// DownloadVersion locates the content of a version for delivery under the
// current name of its file.
func (s *Service) DownloadVersion(ctx context.Context, p Principal, id string) (Content, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return Content{}, err
	}
	v, o, err := s.versionFor(ctx, s.store, p, id)
	if err != nil {
		return Content{}, err
	}
	o.BlobID, o.Size, o.SHA256, o.ContentType, o.ModifiedAt = v.BlobID, v.Size, v.SHA256, v.ContentType, v.ModifiedAt
	return s.content(o), nil
}

// RestoreVersion makes a version the current content of its file again.
// Only the content and what follows from it change; the ID, the metadata, the
// signed links and the symlinks of the file stay. The replaced content
// becomes a version itself, even while the history is disabled, so that a
// restore can always be undone. ifMatch, when non-zero, must equal the
// current revision of the file.
func (s *Service) RestoreVersion(ctx context.Context, p Principal, id string, ifMatch int64) (api.Object, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return api.Object{}, err
	}
	now := s.now()
	var result domain.Object
	err := s.store.Update(ctx, func(w Writer) error {
		v, o, err := s.versionFor(ctx, w, p, id)
		if err != nil {
			return err
		}
		if ifMatch != 0 && ifMatch != o.Revision {
			return revisionMismatch(o.Revision)
		}
		// The blob moves from the version to the file: a blob always has
		// exactly one owner.
		if err := w.DeleteVersion(ctx, v.ID); err != nil {
			return err
		}
		c := newContent{blobID: v.BlobID, size: v.Size, sha256: v.SHA256, contentType: v.ContentType, modifiedAt: v.ModifiedAt}
		if err := s.replaceContent(ctx, w, &o, c, p.KeyID, now, true); err != nil {
			return err
		}
		result = o
		return w.UpdateObject(ctx, o)
	})
	if err != nil {
		return api.Object{}, err
	}
	return s.objectDTO(result, p.Prefix, now), nil
}

// PurgeVersion permanently deletes one version (admin only).
func (s *Service) PurgeVersion(ctx context.Context, p Principal, id string) error {
	if err := p.require(api.ScopeAdmin); err != nil {
		return err
	}
	now := s.now()
	return s.store.Update(ctx, func(w Writer) error {
		v, _, err := s.versionFor(ctx, w, p, id)
		if err != nil {
			return err
		}
		return s.dropVersions(ctx, w, []domain.Version{v}, now)
	})
}

// PurgeVersions permanently deletes every version of a file, keeping its
// current content (admin only).
func (s *Service) PurgeVersions(ctx context.Context, p Principal, path string) (api.PurgeVersionsResponse, error) {
	o, err := s.versionedFile(ctx, p, api.ScopeAdmin, path)
	if err != nil {
		return api.PurgeVersionsResponse{}, err
	}
	now := s.now()
	var out api.PurgeVersionsResponse
	err = s.store.Update(ctx, func(w Writer) error {
		// The file may have moved out of the key's prefix since the lookup.
		cur, err := w.ObjectByID(ctx, o.ID)
		if isNotFound(err) || (err == nil && cur.Path != o.Path) {
			return notFoundf("object not found: %s", o.Path)
		}
		if err != nil {
			return err
		}
		vs, err := w.ListVersions(ctx, o.ID, 0, 0)
		if err != nil {
			return err
		}
		out.Purged = len(vs)
		return s.dropVersions(ctx, w, vs, now)
	})
	return out, err
}

// janitorVersions deletes versions replaced longer ago than the retention
// period, whether their file is live or in the trash.
func (s *Service) janitorVersions(ctx context.Context, now time.Time) (int, error) {
	const batch = 500
	total := 0
	for {
		old, err := s.store.VersionsReplacedBefore(ctx, now.Add(-s.opts.VersionRetention), batch)
		if err != nil || len(old) == 0 {
			return total, err
		}
		dropped := 0
		err = s.store.Update(ctx, func(w Writer) error {
			dropped = 0
			for _, v := range old {
				// A version may have been restored or purged meanwhile; its
				// blob then belongs to someone else or is already queued.
				err := s.dropVersions(ctx, w, []domain.Version{v}, now)
				if isNotFound(err) {
					continue
				}
				if err != nil {
					return err
				}
				dropped++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += dropped
		if len(old) < batch || dropped == 0 {
			return total, nil
		}
	}
}
