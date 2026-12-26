package blob

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/ids"
)

// partsUpload is the upload token of this backend. The staging file is named
// after the blob, so there is nothing else to remember; a session started on
// another backend carries a different token and is refused.
const partsUpload = "fs"

// A resumable upload grows one file in tmp/parts/, which is on the same
// filesystem as blobs/ (Open checks tmp/). CleanTmp skips directories, so an
// upload may pause for longer than an ordinary temporary file lives.

func (s Backend) partPath(id, upload string) (string, error) {
	if !ids.Valid(id) {
		return "", fmt.Errorf("invalid blob id %q", id)
	}
	if upload != partsUpload {
		return "", content.ErrPartsLost
	}
	return filepath.Join(s.partsDir, id), nil
}

// BeginParts creates the staging file.
func (s Backend) BeginParts(ctx context.Context, id string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := s.partPath(id, partsUpload)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- path is derived from a validated blob ID.
	if err != nil {
		return "", fmt.Errorf("create upload: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("create upload: %w", err)
	}
	return partsUpload, syncDir(s.partsDir)
}

// PutPart writes a part at its offset and syncs it. Whatever lies beyond the
// offset belongs to an attempt that was never acknowledged and is cut off.
func (s Backend) PutPart(ctx context.Context, id, upload string, _ int, offset int64, data []byte) (_ string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	path, err := s.partPath(id, upload)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0) // #nosec G304 -- path is derived from a validated blob ID.
	if errors.Is(err, fs.ErrNotExist) {
		return "", content.ErrPartsLost
	}
	if err != nil {
		return "", fmt.Errorf("open upload: %w", err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("close upload: %w", cerr)
		}
	}()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat upload: %w", err)
	}
	if fi.Size() < offset {
		return "", content.ErrPartsLost
	}
	if err := f.Truncate(offset); err != nil {
		return "", fmt.Errorf("truncate upload: %w", err)
	}
	if _, err := f.WriteAt(data, offset); err != nil {
		return "", fmt.Errorf("write part: %w", err)
	}
	if err := syncFile(f); err != nil {
		return "", fmt.Errorf("fsync part: %w", err)
	}
	return "", nil
}

// CompleteParts publishes the staging file as the blob, in the same order of
// steps as Pending.Commit.
func (s Backend) CompleteParts(ctx context.Context, id, upload string, _ []content.Part, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := s.partPath(id, upload)
	if err != nil {
		return err
	}
	dst, err := s.absPath(id)
	if err != nil {
		return err
	}
	published := func() error {
		if fi, err := os.Stat(dst); err != nil || fi.Size() != size {
			return content.ErrPartsLost
		}
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0) // #nosec G304 -- path is derived from a validated blob ID.
	if errors.Is(err, fs.ErrNotExist) {
		return published()
	}
	if err != nil {
		return fmt.Errorf("open upload: %w", err)
	}
	if fi, err := f.Stat(); err != nil || fi.Size() != size {
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("stat upload: %w", err)
		}
		return content.ErrPartsLost
	}
	if err := finishFile(f); err != nil {
		return err
	}
	if err := s.mkShard(id); err != nil {
		return err
	}
	if err := os.Link(path, dst); errors.Is(err, fs.ErrExist) {
		// An earlier attempt stopped between the link and its record.
		if err := published(); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("commit blob: %w", err)
	}
	if err := syncDir(filepath.Dir(dst)); err != nil {
		return err
	}
	_ = os.Remove(path) // a leftover name is cleaned up with abandoned uploads
	return nil
}

// AbortParts removes the staging file.
func (s Backend) AbortParts(_ context.Context, id, upload string) error {
	path, err := s.partPath(id, upload)
	if errors.Is(err, content.ErrPartsLost) {
		return nil // started on another backend
	}
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove upload: %w", err)
	}
	return nil
}

// CleanParts removes staging files that no session refers to.
func (s Backend) CleanParts(ctx context.Context, cutoff time.Time, keep func(id string) bool) (int, error) {
	entries, err := os.ReadDir(s.partsDir)
	if err != nil {
		return 0, fmt.Errorf("read upload directory: %w", err)
	}
	removed := 0
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		info, err := e.Info()
		if err != nil || e.IsDir() || !info.ModTime().Before(cutoff) || keep(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(s.partsDir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

var _ content.PartStore = Backend{}
