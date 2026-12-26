package blobtest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/ids"
)

// PartsStore is a backend that supports resumable uploads.
type PartsStore interface {
	content.Store
	content.PartStore
}

// partSize is the smallest part S3 accepts before the last one.
const partSize = 5 << 20

// RunParts verifies the resumable upload contract: publication only on
// completion, repeatable steps, detection of lost parts, and cleanup. lists
// tells whether the backend can enumerate uploads, which cleanup needs.
func RunParts(t *testing.T, lists bool, newStore func(*testing.T) PartsStore) {
	t.Helper()
	ctx := context.Background()
	never := func(string) bool { return false }
	data := make([]byte, 2*partSize+123)
	for i := range data {
		data[i] = byte(i * 7 >> 3)
	}
	begin := func(t *testing.T, s PartsStore) (id, upload string) {
		t.Helper()
		id = ids.NewULID(nil).New()
		upload, err := s.BeginParts(ctx, id)
		if err != nil || upload == "" {
			t.Fatalf("begin: %q %v", upload, err)
		}
		return id, upload
	}
	put := func(t *testing.T, s PartsStore, id, upload string, number int) content.Part {
		t.Helper()
		off := (number - 1) * partSize
		b := data[off:min(off+partSize, len(data))]
		token, err := s.PutPart(ctx, id, upload, number, int64(off), b)
		if err != nil {
			t.Fatalf("part %d: %v", number, err)
		}
		return content.Part{Number: number, Size: int64(len(b)), Token: token}
	}
	invisible := func(t *testing.T, s PartsStore, id string) {
		t.Helper()
		if f, err := s.Open(ctx, id, 0, -1); !errors.Is(err, content.ErrNotFound) {
			if err == nil {
				_ = f.Close()
			}
			t.Fatalf("incomplete blob is visible: %v", err)
		}
		if err := s.Walk(ctx, func(i content.BlobInfo) error { t.Errorf("walk found %s", i.ID); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(t *testing.T, s PartsStore, id string, want []byte) {
		t.Helper()
		f, err := s.Open(ctx, id, 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("content differs: %d bytes, %v", len(got), err)
		}
	}

	t.Run("roundtrip", func(t *testing.T) {
		s := newStore(t)
		id, upload := begin(t, s)
		parts := []content.Part{put(t, s, id, upload, 1)}
		// A part that was stored but never acknowledged is sent again, here
		// after an attempt with other bytes.
		if _, err := s.PutPart(ctx, id, upload, 2, partSize, bytes.Repeat([]byte("x"), partSize)); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, put(t, s, id, upload, 2), put(t, s, id, upload, 3))
		invisible(t, s, id)
		// Completion may be repeated after a lost response or a crash.
		for range 2 {
			if err := s.CompleteParts(ctx, id, upload, parts, int64(len(data))); err != nil {
				t.Fatal(err)
			}
			verify(t, s, id, data)
		}
		// Discarding the finished upload does not touch the blob.
		if err := s.AbortParts(ctx, id, upload); err != nil {
			t.Fatal(err)
		}
		verify(t, s, id, data)
	})
	t.Run("empty", func(t *testing.T) {
		s := newStore(t)
		id, upload := begin(t, s)
		for range 2 {
			if err := s.CompleteParts(ctx, id, upload, nil, 0); err != nil {
				t.Fatal(err)
			}
		}
		verify(t, s, id, nil)
	})
	t.Run("abort", func(t *testing.T) {
		s := newStore(t)
		id, upload := begin(t, s)
		part := put(t, s, id, upload, 1)
		for range 2 {
			if err := s.AbortParts(ctx, id, upload); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.PutPart(ctx, id, upload, 2, partSize, data[:partSize]); !errors.Is(err, content.ErrPartsLost) {
			t.Fatalf("part after abort: %v", err)
		}
		if err := s.CompleteParts(ctx, id, upload, []content.Part{part}, partSize); !errors.Is(err, content.ErrPartsLost) {
			t.Fatalf("complete after abort: %v", err)
		}
		invisible(t, s, id)
	})
	t.Run("clean", func(t *testing.T) {
		if !lists {
			t.Skip("the backend cannot list incomplete uploads")
		}
		s := newStore(t)
		kept, keptUpload := begin(t, s)
		gone, goneUpload := begin(t, s)
		parts := []content.Part{put(t, s, kept, keptUpload, 1)}
		put(t, s, gone, goneUpload, 1)
		if n, err := s.CleanParts(ctx, time.Now().Add(-time.Hour), never); err != nil || n != 0 {
			t.Fatalf("young uploads cleaned: %d %v", n, err)
		}
		n, err := s.CleanParts(ctx, time.Now().Add(time.Hour), func(id string) bool { return id == kept })
		if err != nil || n != 1 {
			t.Fatalf("clean: %d %v", n, err)
		}
		if _, err := s.PutPart(ctx, gone, goneUpload, 2, partSize, data[:partSize]); !errors.Is(err, content.ErrPartsLost) {
			t.Fatalf("part of a cleaned upload: %v", err)
		}
		if err := s.CompleteParts(ctx, kept, keptUpload, parts, partSize); err != nil {
			t.Fatalf("live upload was cleaned: %v", err)
		}
		verify(t, s, kept, data[:partSize])
	})
	t.Run("foreign", func(t *testing.T) {
		// A session started on another backend cannot continue here.
		s := newStore(t)
		id := ids.NewULID(nil).New()
		if _, err := s.PutPart(ctx, id, "elsewhere", 1, 0, data[:partSize]); !errors.Is(err, content.ErrPartsLost) {
			t.Fatalf("part: %v", err)
		}
		if err := s.AbortParts(ctx, id, "elsewhere"); err != nil {
			t.Fatalf("abort: %v", err)
		}
	})
}
