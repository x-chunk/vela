package service

import (
	"context"
	"errors"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/mimetype"
)

// Moves of a single object, including the mode that editors need
// (docs/SPEC-replace.md): they save by writing a temporary file and renaming
// it over the real one. A plain overwriting move would send the real file,
// with its links and metadata, to the trash and put a stranger in its place.
// With Replace only the content changes hands.

// maxReplaceAttempts bounds how often a replacing move starts over because
// one of the files changed while its content type was being detected.
const maxReplaceAttempts = 3

var errReplaceStale = errors.New("files changed during content type detection")

func (s *Service) moveOne(ctx context.Context, p Principal, req api.MoveRequest) (api.MoveResponse, error) {
	from, err := api.CleanObjectPath(req.From)
	if err != nil {
		return api.MoveResponse{}, pathError(err)
	}
	to, err := api.CleanObjectPath(req.To)
	if err != nil {
		return api.MoveResponse{}, pathError(err)
	}
	if err := p.checkPath(from); err != nil {
		return api.MoveResponse{}, err
	}
	if err := p.checkPath(to); err != nil {
		return api.MoveResponse{}, err
	}
	if from == to {
		return api.MoveResponse{}, invalidf("source and destination are the same: %s", from)
	}
	if req.Replace && req.Overwrite {
		return api.MoveResponse{}, invalidf("set either replace, which keeps the file at the destination, or overwrite, which moves it to the trash")
	}
	for attempt := 1; ; attempt++ {
		var typ replacedType
		if req.Replace {
			if typ, err = s.detectReplacedType(ctx, from, to); err != nil {
				return api.MoveResponse{}, err
			}
		}
		out, err := s.moveOnce(ctx, p, req, from, to, typ)
		if !errors.Is(err, errReplaceStale) {
			return out, err
		}
		if attempt == maxReplaceAttempts {
			return api.MoveResponse{}, newErr(ErrConflict, nil, "the files keep changing; retry the move")
		}
	}
}

func (s *Service) moveOnce(ctx context.Context, p Principal, req api.MoveRequest, from, to string, typ replacedType) (api.MoveResponse, error) {
	now := s.now()
	out := api.MoveResponse{Moved: 1}
	var result domain.Object
	err := s.store.Update(ctx, func(w Writer) error {
		src, err := w.ObjectByPath(ctx, from)
		if isNotFound(err) {
			return notFoundf("object not found: %s", from)
		}
		if err != nil {
			return err
		}
		if err := checkRevision(src, req.FromRevision, "from"); err != nil {
			return err
		}
		dst, err := w.ObjectByPath(ctx, to)
		occupied := err == nil
		switch {
		case occupied:
			if err := checkRevision(dst, req.ToRevision, "to"); err != nil {
				return err
			}
		case !isNotFound(err):
			return err
		case req.ToRevision != 0:
			return newErr(ErrPreconditionFailed, map[string]any{"precondition": "to"}, "object does not exist: %s", to)
		}
		if occupied && req.Replace {
			out.Replaced = true
			out.TrashID, out.SymlinksAffected, err = s.replaceFile(ctx, w, p, src, &dst, typ, now)
			result = dst
			return err
		}
		if err := s.clearTarget(ctx, w, p, to, req.Overwrite, now); err != nil {
			return err
		}
		// The source vacates its path, so moving "a" to "a/b" is legal.
		if err := checkConflicts(ctx, w, to, map[string]bool{from: true}); err != nil {
			return err
		}
		if err := s.vacate(ctx, w, to, now); err != nil {
			return err
		}
		src.Path = to
		src.UpdatedAt = now
		src.Revision++
		result = src
		return w.UpdateObject(ctx, src)
	})
	if err != nil {
		return api.MoveResponse{}, err
	}
	if req.Replace || req.FromRevision != 0 || req.ToRevision != 0 {
		dto := s.objectDTO(result, p.Prefix, now)
		out.Object = &dto
	}
	return out, nil
}

// checkRevision enforces an expected revision; which names the side of a
// move in the error details.
func checkRevision(o domain.Object, want int64, which string) error {
	if want == 0 || want == o.Revision {
		return nil
	}
	return newErr(ErrPreconditionFailed, map[string]any{"current_revision": o.Revision, "precondition": which},
		"revision mismatch: %s is at revision %d", o.Path, o.Revision)
}

// replaceFile gives the content of src to dst and removes src, inside a
// transaction. The previous content of dst joins its history. It returns the
// trash entry that holds what else src contained, if anything, and the number
// of symlinks that pointed at src.
func (s *Service) replaceFile(ctx context.Context, w Writer, p Principal, src domain.Object, dst *domain.Object, typ replacedType, now time.Time) (string, int, error) {
	if dst.IsSymlink() {
		return "", 0, isSymlinkError(dst.Path)
	}
	if src.IsSymlink() {
		return "", 0, newErr(ErrIsSymlink, map[string]any{"path": src.Path},
			"%s is a symlink and has no content of its own to replace %s with", src.Path, dst.Path)
	}
	if mimetype.NeedsContent(dst.Path) && (typ.srcBlob != src.BlobID || typ.dstBlob != dst.BlobID) {
		return "", 0, errReplaceStale
	}
	c := newContent{blobID: src.BlobID, size: src.Size, sha256: src.SHA256, contentType: dst.ContentType, modifiedAt: src.ModifiedAt}
	if typ.contentType != "" && dst.ContentType == typ.detected {
		c.contentType = typ.contentType
	}
	trashID, err := s.consumeFile(ctx, w, p, src, now)
	if err != nil {
		return "", 0, err
	}
	if err := s.replaceContent(ctx, w, dst, c, p.KeyID, now, false); err != nil {
		return "", 0, err
	}
	if err := w.UpdateObject(ctx, *dst); err != nil {
		return "", 0, err
	}
	affected, err := symlinksAffected(ctx, w, []domain.Object{src}, p.Prefix)
	return trashID, affected, err
}

// consumeFile removes a file whose current blob the caller has taken over.
// Its earlier contents must not disappear with it: only an admin key may
// destroy content, and a key with rw could otherwise wipe a history by moving
// the file over another one. Merging them into the history of the destination
// would push out that file's own versions, so a file with a history goes to
// the trash instead, with its newest version as the content. An ordinary
// temporary file has no history and simply ends here. Empty versions, which
// hold nothing to lose, do not count: programs often create a file empty and
// fill it in a second step, and every save would leave a trash entry.
func (s *Service) consumeFile(ctx context.Context, w Writer, p Principal, o domain.Object, now time.Time) (string, error) {
	vs, err := w.ListVersions(ctx, o.ID, 0, 0)
	if err != nil {
		return "", err
	}
	var kept, empty []domain.Version
	for _, v := range vs {
		if v.Size == 0 {
			empty = append(empty, v)
		} else {
			kept = append(kept, v)
		}
	}
	if err := s.dropVersions(ctx, w, empty, now); err != nil {
		return "", err
	}
	if len(kept) == 0 {
		if err := w.DeleteObject(ctx, o.ID); err != nil {
			return "", err
		}
		_, err := w.DeleteLinksByObject(ctx, o.ID)
		return "", err
	}
	newest := kept[0]
	if err := w.DeleteVersion(ctx, newest.ID); err != nil {
		return "", err
	}
	o.BlobID, o.Size, o.SHA256, o.ContentType, o.ModifiedAt = newest.BlobID, newest.Size, newest.SHA256, newest.ContentType, newest.ModifiedAt
	return s.trashObject(ctx, w, o, p.KeyID, now)
}

// replacedType is the outcome of looking at both files before a replacing
// move: the blobs it read, "" when the name of the destination settles the
// type or a file was missing.
type replacedType struct {
	srcBlob, dstBlob string
	// detected is the type the server would choose for the present content
	// of the destination, contentType the one for its new content.
	detected, contentType string
}

// detectReplacedType decides the content type of the destination before the
// transaction, because it may have to read from the blob store. The type is
// metadata the destination keeps, with one exception: when its name does not
// determine the type and the present one merely describes the old bytes, it
// is detected again for the new ones.
func (s *Service) detectReplacedType(ctx context.Context, from, to string) (replacedType, error) {
	if !mimetype.NeedsContent(to) {
		return replacedType{}, nil
	}
	src, err := s.store.ObjectByPath(ctx, from)
	if err != nil || src.IsSymlink() {
		return replacedType{}, ignoreNotFound(err) // the transaction reports it
	}
	dst, err := s.store.ObjectByPath(ctx, to)
	if err != nil || dst.IsSymlink() {
		return replacedType{}, ignoreNotFound(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sniff, err := s.sniffBlob(ctx, src.BlobID, src.Size)
	if err != nil {
		// Never replace readable content with a blob that cannot be read.
		return replacedType{}, err
	}
	out := replacedType{srcBlob: src.BlobID, dstBlob: dst.BlobID, contentType: mimetype.Detect(to, sniff)}
	if sniff, err = s.sniffBlob(ctx, dst.BlobID, dst.Size); err != nil {
		if ctx.Err() != nil {
			return replacedType{}, err
		}
		// Damaged content is a good reason to replace it, not to refuse.
		s.log.Warn("could not read the content being replaced", "object_id", dst.ID, "error", err)
		out.detected = dst.ContentType
		return out, nil
	}
	out.detected = mimetype.Detect(to, sniff)
	return out, nil
}

func ignoreNotFound(err error) error {
	if isNotFound(err) {
		return nil
	}
	return err
}
