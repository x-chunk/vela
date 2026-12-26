// Package content defines the backend-independent contract for immutable blobs.
// It contains no transport, database, or filesystem policy.
package content

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"
)

// Backend errors are shared so callers need not inspect implementation errors.
var (
	ErrNotFound         = errors.New("blob not found")
	ErrTooLarge         = errors.New("blob exceeds size limit")
	ErrChecksumMismatch = errors.New("blob checksum mismatch")
	// ErrPartsLost means that the stored parts of an upload are gone or do
	// not match what was acknowledged, so the upload cannot continue.
	ErrPartsLost = errors.New("upload parts are gone")
)

// PutOptions bounds an upload and optionally verifies its digest.
type PutOptions struct {
	MaxSize      int64
	SizeHint     int64
	ContentType  string
	ExpectSHA256 string
}

// PutResult describes the bytes actually persisted.
type PutResult struct {
	Size   int64
	SHA256 string
}

// BlobInfo describes a stored blob for orphan discovery.
type BlobInfo struct {
	ID      string
	Size    int64
	ModTime time.Time
}

// Store persists immutable contents under opaque IDs, never logical paths.
// Callers allocate a fresh ID for every write. Failed writes leave no content.
type Store interface {
	Put(context.Context, string, io.Reader, PutOptions) (PutResult, error)
	Open(context.Context, string, int64, int64) (io.ReadCloser, error)
	Delete(context.Context, string) error
	Walk(context.Context, func(BlobInfo) error) error
	Check(context.Context) error
}

// Part is a stored part of a blob that is still being uploaded.
type Part struct {
	Number int // from 1
	Size   int64
	// Token is the backend's receipt for the part.
	Token string
}

// PartStore assembles a blob from parts that arrive in order, in separate
// requests and possibly across restarts of the process. Until CompleteParts
// succeeds, nothing is visible under the blob ID. The upload token returned
// by BeginParts and the receipts of PutPart are kept by the caller.
type PartStore interface {
	// BeginParts prepares an upload of the blob id.
	BeginParts(ctx context.Context, id string) (upload string, err error)
	// PutPart stores a part that starts at offset and returns its receipt.
	// The part is durable when PutPart returns. Storing a number again
	// replaces it. All parts but the last must have the same size.
	PutPart(ctx context.Context, id, upload string, number int, offset int64, data []byte) (token string, err error)
	// CompleteParts publishes the blob of size bytes. Repeating it after a
	// success, for example because the caller crashed before recording it,
	// succeeds again.
	CompleteParts(ctx context.Context, id, upload string, parts []Part, size int64) error
	// AbortParts discards the parts; it does not remove a completed blob.
	// Aborting an unknown upload is not an error.
	AbortParts(ctx context.Context, id, upload string) error
	// CleanParts discards uploads untouched since cutoff, except those of
	// blobs that keep reports as still wanted.
	CleanParts(ctx context.Context, cutoff time.Time, keep func(id string) bool) (int, error)
}

// Stream checks cancellation and size while hashing the consumed bytes.
// Keeping it a Reader (not a ReadSeeker) bounds multipart uploader buffering.
type Stream struct {
	ctx context.Context
	r   io.Reader
	h   interface {
		Write([]byte) (int, error)
		Sum([]byte) []byte
	}
	max, size int64
	err       error
}

// NewStream wraps r with a hard size limit; zero permits only empty content.
func NewStream(ctx context.Context, r io.Reader, max int64) *Stream {
	return &Stream{ctx: ctx, r: r, max: max, h: sha256.New()}
}

// Read hashes only bytes within the limit and preserves source failures.
func (s *Stream) Read(p []byte) (int, error) {
	// Preserve the first read error when its caller cancels transport work.
	if s.err != nil {
		return 0, s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return 0, err
	}

	if int64(len(p)) > s.max-s.size {
		p = p[:min(int64(len(p)), s.max-s.size+1)]
	}
	n, err := s.r.Read(p)
	if int64(n) > s.max-s.size {
		s.err = ErrTooLarge
		return 0, s.err
	}
	s.size += int64(n)
	_, _ = s.h.Write(p[:n])
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

// Result returns the size and SHA-256 of the consumed stream.
func (s *Stream) Result() PutResult {
	return PutResult{Size: s.size, SHA256: hex.EncodeToString(s.h.Sum(nil))}
}

// Err returns the original read failure, even if a transport wraps it.
func (s *Stream) Err() error { return s.err }

// Matches compares a client digest in constant time.
func Matches(expected, actual string) bool {
	return expected == "" || subtle.ConstantTimeCompare([]byte(strings.ToLower(expected)), []byte(actual)) == 1
}

// Reader checks context cancellation for local reads and owns its closer.
type Reader struct {
	Context context.Context
	Source  io.Reader
	Closer  io.Closer
}

// Read observes cancellation before touching the underlying reader.
func (r *Reader) Read(p []byte) (int, error) {
	if err := r.Context.Err(); err != nil {
		return 0, err
	}
	return r.Source.Read(p)
}

// Close releases the underlying resource.
func (r *Reader) Close() error { return r.Closer.Close() }
