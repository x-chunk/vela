package service

import (
	"context"
	"strings"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
)

// Empty directories (docs/SPEC-folders.md). A directory exists while some
// object path runs through it; an explicitly created one contains a
// placeholder, an empty private object that keeps it alive without files.
//
// The store hides placeholders from every lookup and listing by default, so
// the rest of the service handles paths as if they did not exist. What has to
// know about them is here and in the operations on whole trees:
//
//   - a placeholder gives way to any real object written to its path
//     (vacate), so a hidden object never causes a conflict of its own;
//   - recursive moves and deletions take placeholders along but do not count
//     them, and a restore brings back those of the directories it returns to;
//   - structural checks (checkConflicts) see them: an empty directory is
//     still a directory.

// vacate removes a placeholder from a path that a real object is about to
// take. Placeholders are deleted for good: there is nothing in them to keep.
func (s *Service) vacate(ctx context.Context, w Writer, path string, now time.Time) error {
	if !strings.HasSuffix(path, "/"+api.PlaceholderName) {
		return nil
	}
	o, err := w.PlaceholderAt(ctx, api.ParentPrefix(path))
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.dropPlaceholder(ctx, w, o, now)
}

// insertObject adds a real object at a path that the caller has checked.
func (s *Service) insertObject(ctx context.Context, w Writer, o domain.Object, now time.Time) error {
	if err := s.vacate(ctx, w, o.Path, now); err != nil {
		return err
	}
	return w.InsertObject(ctx, o)
}

func (s *Service) dropPlaceholder(ctx context.Context, w Writer, o domain.Object, now time.Time) error {
	if err := w.DeleteObject(ctx, o.ID); err != nil {
		return err
	}
	return s.queueBlob(ctx, w, o.BlobID, now)
}

// conflictLocation names what stands in the way at path without mentioning
// a placeholder: the directory it stands for.
func conflictLocation(path string) string {
	if api.BaseName(path) == api.PlaceholderName {
		return api.ParentPrefix(path)
	}
	return path
}

// countFiles counts the objects that are not placeholders.
func countFiles(objs []domain.Object) int {
	n := 0
	for i := range objs {
		if !objs[i].Placeholder {
			n++
		}
	}
	return n
}

// CreateFolder makes a directory exist on its own, and reports whether it did
// not exist at all before. Creating one that exists is not an error; an
// implicit directory, which exists only through its files, becomes explicit.
func (s *Service) CreateFolder(ctx context.Context, p Principal, rawPath string) (api.Folder, bool, error) {
	prefix, err := folderFor(p, api.ScopeRW, rawPath)
	if err != nil {
		return api.Folder{}, false, err
	}
	// Repeating the request is common (mkdir -p, a retry) and needs no blob.
	if _, err := s.store.PlaceholderAt(ctx, prefix); err == nil {
		f, err := s.describeFolder(ctx, s.store, prefix, prefix)
		return f, false, err
	} else if !isNotFound(err) {
		return api.Folder{}, false, err
	}
	b, err := s.writeBlob(ctx, strings.NewReader(""), 0, "")
	if err != nil {
		return api.Folder{}, false, err
	}
	now := s.now()
	var (
		out           api.Folder
		created, used bool
	)
	err = s.store.Update(ctx, func(w Writer) error {
		first, err := w.FirstUnder(ctx, prefix)
		if err != nil {
			return err
		}
		created = first == ""
		if _, err := w.PlaceholderAt(ctx, prefix); isNotFound(err) {
			path := prefix + api.PlaceholderName
			if _, err := w.ObjectByPath(ctx, path); err == nil {
				// A user's own file. The directory exists, but nothing would
				// keep it when that file goes.
				return newErr(ErrPathConflict, map[string]any{"conflicting_path": path},
					"a file named %s is in the way; rename it to create the directory", path)
			} else if !isNotFound(err) {
				return err
			}
			if err := checkConflicts(ctx, w, path, nil); err != nil {
				return err
			}
			// Private whatever the default visibility is: nothing may ever
			// serve it.
			err := w.InsertObject(ctx, domain.Object{
				ID: s.ids.New(), Path: path, Kind: domain.KindFile, Placeholder: true, BlobID: b.id, SHA256: b.sha256,
				ContentType: "application/octet-stream", Disposition: api.Inline, Visibility: api.Private, Tags: []string{},
				CreatedAt: now, UpdatedAt: now, ModifiedAt: now, Revision: 1,
			})
			if err != nil {
				return err
			}
			used = true
		} else if err != nil {
			return err
		}
		out, err = s.describeFolder(ctx, w, prefix, prefix)
		return err
	})
	if err != nil || !used {
		s.deleteBlob(b.id)
	}
	if err != nil {
		return api.Folder{}, false, err
	}
	return out, created, nil
}

// StatFolder tells an existing directory from a missing one. A key may ask
// about a directory above its prefix, but the answer covers only the prefix.
func (s *Service) StatFolder(ctx context.Context, p Principal, rawPath string) (api.Folder, error) {
	if err := p.require(api.ScopeRO); err != nil {
		return api.Folder{}, err
	}
	prefix, err := api.CleanPrefix(rawPath)
	if err != nil {
		return api.Folder{}, pathError(err)
	}
	within, err := p.scopeListing(prefix)
	if err != nil {
		return api.Folder{}, err
	}
	return s.describeFolder(ctx, s.store, prefix, narrower(prefix, within))
}

// narrower returns the part of the directory prefix that a listing covers:
// the key prefix within if it lies below, and the directory itself otherwise.
func narrower(prefix, within string) string {
	if len(within) > len(prefix) {
		return within
	}
	return prefix
}

// describeFolder describes the directory prefix by the objects below scope,
// which is prefix itself or the part of it that the key can see.
func (s *Service) describeFolder(ctx context.Context, r Reader, prefix, scope string) (api.Folder, error) {
	out := api.Folder{Path: prefix}
	own := ""
	if scope == prefix {
		if o, err := r.PlaceholderAt(ctx, prefix); err == nil {
			out.Explicit, own = true, o.Path
		} else if !isNotFound(err) {
			return out, err
		}
	}
	other, err := r.FirstUnderExcept(ctx, scope, own)
	if err != nil {
		return out, err
	}
	out.Empty = other == ""
	if out.Empty && !out.Explicit && prefix != "" {
		return out, notFoundf("directory not found: %s", prefix)
	}
	return out, nil
}

// RemoveFolder deletes an explicitly created directory if nothing else is in
// it. The check and the deletion share a transaction, so a file that arrives
// at the same moment is either seen or finds the directory gone; it is never
// deleted. Nothing goes to the trash.
func (s *Service) RemoveFolder(ctx context.Context, p Principal, rawPath string) error {
	prefix, err := folderFor(p, api.ScopeRW, rawPath)
	if err != nil {
		return err
	}
	now := s.now()
	return s.store.Update(ctx, func(w Writer) error {
		f, err := s.describeFolder(ctx, w, prefix, prefix)
		if err != nil {
			return err
		}
		if !f.Empty {
			return newErr(ErrNotEmpty, map[string]any{"path": prefix}, "the directory is not empty: %s", prefix)
		}
		o, err := w.PlaceholderAt(ctx, prefix)
		if err != nil {
			return err
		}
		return s.dropPlaceholder(ctx, w, o, now)
	})
}

func folderFor(p Principal, need api.Scope, rawPath string) (string, error) {
	if err := p.require(need); err != nil {
		return "", err
	}
	prefix, err := api.CleanFolderPath(rawPath)
	if err != nil {
		return "", pathError(err)
	}
	return prefix, p.checkPath(prefix)
}

// restorePlaceholder returns a placeholder from the trash. If its path is
// taken, by another placeholder or a real file, the directory exists anyway
// and the entry has served its purpose. It returns the object now at the path.
func (s *Service) restorePlaceholder(ctx context.Context, w Writer, e domain.TrashEntry, now time.Time) (domain.Object, error) {
	o := e.Object
	if err := w.DeleteTrash(ctx, e.ID); err != nil {
		return o, err
	}
	for _, lookup := range []func() (domain.Object, error){
		func() (domain.Object, error) { return w.PlaceholderAt(ctx, api.ParentPrefix(o.Path)) },
		func() (domain.Object, error) { return w.ObjectByPath(ctx, o.Path) },
	} {
		if occupant, err := lookup(); err == nil {
			return occupant, s.queueBlob(ctx, w, o.BlobID, now)
		} else if !isNotFound(err) {
			return o, err
		}
	}
	if err := checkConflicts(ctx, w, o.Path, nil); err != nil {
		return o, err
	}
	o.UpdatedAt = now
	o.Revision++
	return o, w.InsertObject(ctx, o)
}

// restoreFolders brings back the explicit directories that a file returns
// to: the placeholders above it that the same recursive deletion moved to the
// trash. Only those within the key's prefix are touched.
func (s *Service) restoreFolders(ctx context.Context, w Writer, p Principal, e domain.TrashEntry, now time.Time) error {
	for _, dir := range api.Ancestors(e.Object.Path) {
		path := dir + "/" + api.PlaceholderName
		if !api.IsWithin(path, p.Prefix) {
			continue
		}
		entries, err := w.ListTrash(ctx, domain.TrashQuery{Path: path, IncludePlaceholders: true})
		if err != nil {
			return err
		}
		for _, f := range entries {
			if f.Object.Placeholder && f.DeletedAt.Equal(e.DeletedAt) && f.DeletedBy == e.DeletedBy {
				if _, err := s.restorePlaceholder(ctx, w, f, now); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
