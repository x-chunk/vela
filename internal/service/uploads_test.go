package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
	"go.xchunk.org/vela/internal/wire"
)

// uploadEnv has parts of four bytes, so that short strings span several.
func uploadEnv(t *testing.T, adjust func(*service.Options)) *env {
	return newEnvWith(t, func(o *service.Options) {
		o.UploadPartSize = 4
		if adjust != nil {
			adjust(o)
		}
	})
}

func (e *env) startUpload(req api.CreateUploadRequest) api.UploadSession {
	e.t.Helper()
	u, err := e.svc.CreateUpload(e.ctx, e.admin, req)
	if err != nil {
		e.t.Fatalf("start upload: %v", err)
	}
	return u
}

func (e *env) part(id string, n int, data string) (api.UploadSession, error) {
	return e.svc.PutUploadPart(e.ctx, e.admin, id, service.UploadPartInput{Number: n, Body: strings.NewReader(data), ContentLength: int64(len(data))})
}

// send uploads content part by part from the first missing one.
func (e *env) send(u api.UploadSession, data string) {
	e.t.Helper()
	for n := u.ReceivedParts + 1; n <= u.Parts(); n++ {
		off := int64(n-1) * u.PartSize
		if _, err := e.part(u.ID, n, data[off:off+u.PartLength(n)]); err != nil {
			e.t.Fatalf("part %d: %v", n, err)
		}
	}
}

func (e *env) complete(id, data string) (api.Object, bool, error) {
	return e.svc.CompleteUpload(e.ctx, e.admin, id, api.CompleteUploadRequest{SHA256: sha(data)})
}

func (e *env) openUploads() int {
	e.t.Helper()
	l, err := e.svc.ListUploads(e.ctx, e.admin, "")
	if err != nil {
		e.t.Fatal(err)
	}
	return len(l.Uploads)
}

func TestResumableUploadCreates(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	const data = "resumable content"
	when := t0.Add(-time.Hour)
	exp := t0.Add(72 * time.Hour)
	u := e.startUpload(api.CreateUploadRequest{
		Path: "/big/file.bin", Size: int64(len(data)), ClientRef: "ref 1", ContentType: "text/plain", Visibility: ptr(api.Public),
		Title: ptr("T"), Description: ptr("D"), Tags: &[]string{"B", "a"}, Disposition: ptr(api.Attachment), ExpiresAt: &exp, ModifiedAt: &when, CreateOnly: true,
	})
	if u.Path != "big/file.bin" || u.PartSize != 4 || u.Parts() != 5 || u.PartLength(5) != 1 || u.ReceivedParts != 0 ||
		u.ClientRef != "ref 1" || u.Completed || !u.ExpiresAt.Equal(t0.Add(24*time.Hour)) {
		t.Fatalf("session = %+v", u)
	}
	e.send(u, data)
	st, err := e.svc.StatUpload(e.ctx, e.admin, u.ID)
	if err != nil || st.ReceivedParts != 5 || st.ReceivedBytes != int64(len(data)) || st.Completed {
		t.Fatalf("received = %+v, %v", st, err)
	}
	// Nothing is visible, or reserved, until the session completes.
	_, err = e.svc.Stat(e.ctx, e.admin, "big/file.bin")
	wantErr(t, err, service.ErrNotFound)

	o, created, err := e.complete(u.ID, data)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	if o.Path != "big/file.bin" || o.Size != int64(len(data)) || o.SHA256 != sha(data) || o.ContentType != "text/plain; charset=utf-8" ||
		o.Visibility != api.Public || o.Title != "T" || o.Description != "D" || strings.Join(o.Tags, ",") != "b,a" || o.Disposition != api.Attachment ||
		!o.ExpiresAt.Equal(exp) || !o.ModifiedAt.Equal(when) || o.Revision != 1 {
		t.Errorf("object = %+v", o)
	}
	if got := e.content("big/file.bin"); got != data {
		t.Errorf("content = %q", got)
	}
	if n := e.openUploads(); n != 0 {
		t.Errorf("%d sessions still open", n)
	}
	if n := e.countFiles("tmp"); n != 0 {
		t.Errorf("%d temporary files left", n)
	}
	e.sweep()
	if got := e.content("big/file.bin"); got != data {
		t.Errorf("content after the janitor = %q", got)
	}
}

func TestResumableUploadOverwrites(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	orig, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{Path: "a", Body: stringsReader("old"), ContentLength: -1, Tags: &[]string{"keep"}, Title: ptr("T")})
	if err != nil {
		t.Fatal(err)
	}
	const data = "\x89PNG\r\n\x1a\n and more"
	u := e.startUpload(api.CreateUploadRequest{Path: "a", Size: int64(len(data)), SHA256: strings.ToUpper(sha(data)), IfRevision: 1})
	e.send(u, data)
	// The digest given at the start is enough.
	o, created, err := e.svc.CompleteUpload(e.ctx, e.admin, u.ID, api.CompleteUploadRequest{})
	if err != nil || created {
		t.Fatal(created, err)
	}
	// The type is detected from the first bytes, although they arrived in
	// another request (and, with parts this small, only four of them).
	if o.ID != orig.ID || o.Revision != 2 || o.Title != "T" || len(o.Tags) != 1 || o.SHA256 != sha(data) {
		t.Errorf("object = %+v", o)
	}
	if vs := e.versions("a"); len(vs) != 1 || vs[0].SHA256 != orig.SHA256 {
		t.Errorf("versions = %+v", vs)
	}
}

func TestResumableUploadDetectsType(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, func(o *service.Options) { o.UploadPartSize = 600 })
	data := "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 1000)
	u := e.startUpload(api.CreateUploadRequest{Path: "picture", Size: int64(len(data))})
	e.send(u, data)
	if o, _, err := e.complete(u.ID, data); err != nil || o.ContentType != "image/png" {
		t.Errorf("object = %+v, %v", o, err)
	}
}

func TestEmptyResumableUpload(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	u := e.startUpload(api.CreateUploadRequest{Path: "empty", Size: 0})
	_, err := e.part(u.ID, 1, "")
	wantErr(t, err, service.ErrInvalidRequest)
	o, created, err := e.complete(u.ID, "")
	if err != nil || !created || o.Size != 0 || e.content("empty") != "" {
		t.Errorf("object = %+v, %v", o, err)
	}
}

// TestLostResponses repeats every request, as a client does that did not get
// the answer.
func TestLostResponses(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	const data = "0123456789"
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 10, CreateOnly: true})
	for n, s := range []string{"0123", "4567", "89"} {
		for range 2 {
			st, err := e.part(u.ID, n+1, s)
			if err != nil || st.ReceivedParts != n+1 {
				t.Fatalf("part %d = %+v, %v", n+1, st, err)
			}
		}
	}
	// A late duplicate with other bytes changes nothing either.
	if st, err := e.part(u.ID, 1, "XXXX"); err != nil || st.ReceivedParts != 3 {
		t.Fatalf("late duplicate = %+v, %v", st, err)
	}
	first, created, err := e.complete(u.ID, data)
	if err != nil || !created {
		t.Fatal(err)
	}
	// Someone else changes the object before the client asks again: the
	// answer is still about the client's own upload.
	e.put("f", "other", api.Public)
	again, created, err := e.complete(u.ID, data)
	if err != nil || !created || again.Revision != 1 || again.SHA256 != first.SHA256 {
		t.Errorf("repeated completion = %+v, %v, %v", again, created, err)
	}
	if e.content("f") != "other" || len(e.versions("f")) != 1 {
		t.Error("a repeated completion wrote again")
	}
	st, err := e.svc.StatUpload(e.ctx, e.admin, u.ID)
	if err != nil || !st.Completed || !st.Created || st.Object == nil || st.Object.Revision != 1 {
		t.Errorf("finished session = %+v, %v", st, err)
	}
	if st, err := e.part(u.ID, 3, "89"); err != nil || !st.Completed {
		t.Errorf("part after the completion = %+v, %v", st, err)
	}
}

func TestPartValidation(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	const data = "0123456789"
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 10})
	put := func(in service.UploadPartInput) error {
		_, err := e.svc.PutUploadPart(e.ctx, e.admin, u.ID, in)
		return err
	}
	for name, tc := range map[string]struct {
		in   service.UploadPartInput
		want error
	}{
		"number 0":        {service.UploadPartInput{Number: 0, Body: stringsReader("0123"), ContentLength: 4}, service.ErrInvalidRequest},
		"past the end":    {service.UploadPartInput{Number: 4, Body: stringsReader(""), ContentLength: 0}, service.ErrInvalidRequest},
		"wrong length":    {service.UploadPartInput{Number: 1, Body: stringsReader("012"), ContentLength: 3}, service.ErrInvalidRequest},
		"cut off":         {service.UploadPartInput{Number: 1, Body: stringsReader("012"), ContentLength: -1}, service.ErrUploadInterrupted},
		"connection lost": {service.UploadPartInput{Number: 1, Body: io.MultiReader(stringsReader("01"), brokenBody{}), ContentLength: 4}, service.ErrUploadInterrupted},
		"too long":        {service.UploadPartInput{Number: 1, Body: stringsReader("01234"), ContentLength: -1}, service.ErrInvalidRequest},
		"bad digest":      {service.UploadPartInput{Number: 1, Body: stringsReader("0123"), ContentLength: 4, SHA256: "xyz"}, service.ErrInvalidRequest},
		"corrupted":       {service.UploadPartInput{Number: 1, Body: stringsReader("0124"), ContentLength: 4, SHA256: sha("0123")}, service.ErrChecksumMismatch},
		"out of order":    {service.UploadPartInput{Number: 2, Body: stringsReader("4567"), ContentLength: 4}, service.ErrConflict},
		"far ahead":       {service.UploadPartInput{Number: 3, Body: stringsReader("89"), ContentLength: 2}, service.ErrConflict},
	} {
		if err := put(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v; want %v", name, err, tc.want)
		}
	}
	_, _, err := e.complete(u.ID, data)
	wantErr(t, err, service.ErrConflict) // incomplete
	// None of that disturbed the session.
	if err := put(service.UploadPartInput{Number: 1, Body: stringsReader("0123"), ContentLength: -1, SHA256: sha("0123")}); err != nil {
		t.Fatal(err)
	}
	st, _ := e.svc.StatUpload(e.ctx, e.admin, u.ID)
	e.send(st, data)
	_, _, err = e.svc.CompleteUpload(e.ctx, e.admin, u.ID, api.CompleteUploadRequest{})
	wantErr(t, err, service.ErrInvalidRequest) // no digest at all
	_, _, err = e.complete(u.ID, "something else")
	wantErr(t, err, service.ErrChecksumMismatch)
	_, err = e.svc.Stat(e.ctx, e.admin, "f")
	wantErr(t, err, service.ErrNotFound)
	if _, _, err := e.complete(u.ID, data); err != nil || e.content("f") != data {
		t.Errorf("completion after the mistakes: %v", err)
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestCreateUploadValidation(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	e.put("taken", "x", api.Public)
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "taken", Path: "ln"}); err != nil {
		t.Fatal(err)
	}
	past := t0.Add(-time.Second)
	for name, tc := range map[string]struct {
		req  api.CreateUploadRequest
		want error
	}{
		"path":          {api.CreateUploadRequest{Path: "a//b", Size: 1}, service.ErrInvalidPath},
		"size":          {api.CreateUploadRequest{Path: "a", Size: -1}, service.ErrInvalidRequest},
		"limit":         {api.CreateUploadRequest{Path: "a", Size: 1<<20 + 1}, service.ErrTooLarge},
		"digest":        {api.CreateUploadRequest{Path: "a", SHA256: "12"}, service.ErrInvalidRequest},
		"ref":           {api.CreateUploadRequest{Path: "a", ClientRef: "\n"}, service.ErrInvalidRequest},
		"tags":          {api.CreateUploadRequest{Path: "a", Tags: &[]string{"no spaces"}}, service.ErrInvalidRequest},
		"expired":       {api.CreateUploadRequest{Path: "a", ExpiresAt: &past}, service.ErrInvalidRequest},
		"both expiries": {api.CreateUploadRequest{Path: "a", ExpiresAt: &past, ClearExpiry: true}, service.ErrInvalidRequest},
		"exists":        {api.CreateUploadRequest{Path: "taken", CreateOnly: true}, service.ErrAlreadyExists},
		"revision":      {api.CreateUploadRequest{Path: "taken", IfRevision: 2}, service.ErrPreconditionFailed},
		"symlink":       {api.CreateUploadRequest{Path: "ln"}, service.ErrIsSymlink},
		"below a file":  {api.CreateUploadRequest{Path: "taken/x"}, service.ErrPathConflict},
	} {
		if _, err := e.svc.CreateUpload(e.ctx, e.admin, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v; want %v", name, err, tc.want)
		}
	}
	if n := e.countFiles("tmp"); n != 0 || e.openUploads() != 0 {
		t.Errorf("refused uploads left %d files", n)
	}
}

// TestConditionsHoldAtCompletion: what matters is the state when the object
// changes, not when the upload began.
func TestConditionsHoldAtCompletion(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	e.put("f", "r1", api.Public)
	byRevision := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 3, IfRevision: 1})
	createOnly := e.startUpload(api.CreateUploadRequest{Path: "new", Size: 3, CreateOnly: true})
	conflict := e.startUpload(api.CreateUploadRequest{Path: "dir", Size: 3})
	for _, u := range []api.UploadSession{byRevision, createOnly, conflict} {
		e.send(u, "abc")
	}
	e.put("f", "r2", api.Public)
	e.put("new", "first", api.Public)
	e.put("dir/x", "x", api.Public)
	for _, tc := range []struct {
		u    api.UploadSession
		want error
	}{{byRevision, service.ErrPreconditionFailed}, {createOnly, service.ErrAlreadyExists}, {conflict, service.ErrPathConflict}} {
		_, _, err := e.complete(tc.u.ID, "abc")
		wantErr(t, err, tc.want)
	}
	if e.content("f") != "r2" || e.content("new") != "first" {
		t.Error("a refused completion changed an object")
	}
	// The session survives the refusal; once the cause is gone it completes.
	if _, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "new"}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := e.complete(createOnly.ID, "abc"); err != nil || !created || e.content("new") != "abc" {
		t.Errorf("completion after the cause is gone: %v", err)
	}
	for _, u := range []api.UploadSession{byRevision, conflict} {
		if err := e.svc.AbortUpload(e.ctx, e.admin, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	e.collectAfterGrace()
	refs, err := e.storage.DB.BlobRefs(e.ctx)
	if n := e.countFiles("blobs"); err != nil || n != len(refs) {
		t.Errorf("%d blobs on disk, %d referenced, %v", n, len(refs), err)
	}
}

// failingStore fails the transaction that would create the object.
type failingStore struct {
	service.Store
	fail bool
}

type failingWriter struct{ service.Writer }

func (failingWriter) InsertObject(context.Context, domain.Object) error {
	return errors.New("disk full")
}

func (s *failingStore) Update(ctx context.Context, fn func(service.Writer) error) error {
	return s.Store.Update(ctx, func(w service.Writer) error {
		if s.fail {
			w = failingWriter{w}
		}
		return fn(w)
	})
}

// TestCompletionSurvivesACrash: the blob is published, but the transaction
// did not commit. Neither the orphan search nor the collector may take the
// blob, and a repeated completion succeeds.
func TestCompletionSurvivesACrash(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	failing := &failingStore{fail: true}
	broken := e.sibling(func(o *service.Options) { o.UploadPartSize = 4 })
	service.DecorateStore(broken, func(real service.Store) service.Store { failing.Store = real; return failing })

	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 6})
	e.send(u, "abcdef")
	if _, _, err := broken.CompleteUpload(e.ctx, e.admin, u.ID, api.CompleteUploadRequest{SHA256: sha("abcdef")}); err == nil {
		t.Fatal("completion succeeded")
	}
	if n := e.countFiles("blobs"); n != 1 {
		t.Fatalf("blobs = %d; want the published one", n)
	}
	e.sweep()
	o, created, err := e.complete(u.ID, "abcdef")
	if err != nil || !created || o.Revision != 1 || e.content("f") != "abcdef" {
		t.Fatalf("second attempt = %+v, %v", o, err)
	}
	// The same, but the client gives up: the published blob goes too.
	u = e.startUpload(api.CreateUploadRequest{Path: "g", Size: 6})
	e.send(u, "ghijkl")
	if _, _, err := broken.CompleteUpload(e.ctx, e.admin, u.ID, api.CompleteUploadRequest{SHA256: sha("ghijkl")}); err == nil {
		t.Fatal("completion succeeded")
	}
	if err := e.svc.AbortUpload(e.ctx, e.admin, u.ID); err != nil {
		t.Fatal(err)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 1 || e.content("f") != "abcdef" {
		t.Errorf("blobs after the abort = %d", n)
	}
}

// TestUploadContinuesAfterARestart reopens the storage between two parts,
// as a restarted velad does, after a part was written but not recorded.
func TestUploadContinuesAfterARestart(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	const data = "0123456789"
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 10})
	if _, err := e.part(u.ID, 1, "0123"); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(e.dataDir, "tmp", "parts")
	entries, err := os.ReadDir(staged)
	if err != nil || len(entries) != 1 {
		t.Fatalf("staging = %v, %v", entries, err)
	}
	f, err := os.OpenFile(filepath.Join(staged, entries[0].Name()), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("garbage of an unrecorded part"); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := e.storage.Close(); err != nil {
		t.Fatal(err)
	}
	if e.storage, err = wire.OpenStorage(e.ctx, e.dataDir, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.storage.Close() })
	// The part size may change in between; the session keeps its own.
	e.svc = e.sibling(func(o *service.Options) { o.UploadPartSize = 100 })

	st, err := e.svc.StatUpload(e.ctx, e.admin, u.ID)
	if err != nil || st.ReceivedParts != 1 || st.ReceivedBytes != 4 || st.PartSize != 4 {
		t.Fatalf("after the restart = %+v, %v", st, err)
	}
	e.send(st, data)
	if _, _, err := e.complete(u.ID, data); err != nil || e.content("f") != data {
		t.Errorf("completion: %v, %q", err, e.content("f"))
	}
}

func TestUploadExpiry(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	idle := e.startUpload(api.CreateUploadRequest{Path: "idle", Size: 8})
	busy := e.startUpload(api.CreateUploadRequest{Path: "busy", Size: 400})
	if _, err := e.part(idle.ID, 1, "abcd"); err != nil {
		t.Fatal(err)
	}
	// Twenty hours pass at a time: the janitor finds parts far older than
	// the age of garbage, but a session in use keeps them.
	n := 0
	for {
		e.clock.Advance(20 * time.Hour)
		n++
		old := time.Now().Add(-1000 * time.Hour)
		staged, _ := filepath.Glob(filepath.Join(e.dataDir, "tmp", "parts", "*"))
		for _, f := range staged {
			if err := os.Chtimes(f, old, old); err != nil {
				t.Fatal(err)
			}
		}
		if r, err := e.svc.RunJanitor(e.ctx); err != nil || r.Err() != nil {
			t.Fatal(err, r.Err())
		}
		if _, err := e.part(busy.ID, n, "wxyz"); err != nil {
			break
		}
	}
	// Extended by every part, but not beyond seven days: 8 × 20 h < 7 d.
	if n != 9 {
		t.Errorf("the busy session ended after %d steps", n)
	}
	_, err := e.svc.StatUpload(e.ctx, e.admin, idle.ID)
	wantErr(t, err, service.ErrNotFound)
	if n := e.countFiles("tmp"); n != 0 || e.openUploads() != 0 {
		t.Errorf("%d staging files left", n)
	}
	var rows int
	if rows, err = e.storage.DB.CountOpenUploads(e.ctx); err != nil || rows != 0 {
		t.Errorf("rows = %d, %v", rows, err)
	}
	// An expired session is gone for the client before any cleanup runs.
	u := e.startUpload(api.CreateUploadRequest{Path: "x", Size: 8})
	e.clock.Advance(24*time.Hour + time.Millisecond)
	_, err = e.part(u.ID, 1, "abcd")
	wantErr(t, err, service.ErrNotFound)
}

func TestFinishedSessionsAreForgotten(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 4})
	e.send(u, "abcd")
	if _, _, err := e.complete(u.ID, "abcd"); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(25 * time.Hour)
	e.sweep()
	if _, err := e.storage.DB.UploadByID(e.ctx, u.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("finished session: %v", err)
	}
	if e.content("f") != "abcd" {
		t.Error("forgetting the session took the object's content")
	}
	// Aborting a finished session does not touch the object either.
	u = e.startUpload(api.CreateUploadRequest{Path: "g", Size: 4})
	e.send(u, "efgh")
	if _, _, err := e.complete(u.ID, "efgh"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AbortUpload(e.ctx, e.admin, u.ID); err != nil {
		t.Fatal(err)
	}
	e.sweep()
	if e.content("g") != "efgh" {
		t.Error("aborting the finished session took the object's content")
	}
}

func TestUploadSessionLimit(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, func(o *service.Options) { o.MaxUploadSessions = 2 })
	a := e.startUpload(api.CreateUploadRequest{Path: "a", Size: 4})
	e.startUpload(api.CreateUploadRequest{Path: "b", Size: 4})
	_, err := e.svc.CreateUpload(e.ctx, e.admin, api.CreateUploadRequest{Path: "c", Size: 4})
	wantErr(t, err, service.ErrTooManyUploads)
	if n := e.countFiles("tmp"); n != 2 {
		t.Errorf("staging files = %d", n)
	}
	// A finished session does not count.
	e.send(a, "abcd")
	if _, _, err := e.complete(a.ID, "abcd"); err != nil {
		t.Fatal(err)
	}
	e.startUpload(api.CreateUploadRequest{Path: "c", Size: 4})
	// Expired ones make room without waiting for the janitor.
	e.clock.Advance(25 * time.Hour)
	e.startUpload(api.CreateUploadRequest{Path: "d", Size: 4})
	if n := e.openUploads(); n != 1 {
		t.Errorf("open sessions = %d", n)
	}
}

func TestUploadScopesAndPrefixes(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	in, out := e.startUpload(api.CreateUploadRequest{Path: "docs/a", Size: 4}), e.startUpload(api.CreateUploadRequest{Path: "other/b", Size: 4})
	e.send(in, "abcd")
	e.send(out, "abcd")
	ro, rw := e.principal(api.ScopeRO, "docs/"), e.principal(api.ScopeRW, "docs/")
	ops := map[string]func(p service.Principal, id string) error{
		"stat": func(p service.Principal, id string) error { _, err := e.svc.StatUpload(e.ctx, p, id); return err },
		"part": func(p service.Principal, id string) error {
			_, err := e.svc.PutUploadPart(e.ctx, p, id, service.UploadPartInput{Number: 1, Body: stringsReader("abcd"), ContentLength: 4})
			return err
		},
		"complete": func(p service.Principal, id string) error {
			_, _, err := e.svc.CompleteUpload(e.ctx, p, id, api.CompleteUploadRequest{SHA256: sha("abcd")})
			return err
		},
		"abort": func(p service.Principal, id string) error { return e.svc.AbortUpload(e.ctx, p, id) },
	}
	for name, op := range ops {
		wantErr(t, op(ro, in.ID), service.ErrForbidden)
		if err := op(rw, out.ID); !errors.Is(err, service.ErrNotFound) {
			t.Errorf("%s outside the prefix: %v", name, err)
		}
	}
	_, err := e.svc.CreateUpload(e.ctx, rw, api.CreateUploadRequest{Path: "other/c", Size: 1})
	wantErr(t, err, service.ErrForbidden)
	_, err = e.svc.CreateUpload(e.ctx, ro, api.CreateUploadRequest{Path: "docs/c", Size: 1})
	wantErr(t, err, service.ErrForbidden)
	_, err = e.svc.ListUploads(e.ctx, ro, "")
	wantErr(t, err, service.ErrForbidden)
	_, err = e.svc.ListUploads(e.ctx, rw, "other/b")
	wantErr(t, err, service.ErrForbidden)
	if l, err := e.svc.ListUploads(e.ctx, rw, ""); err != nil || len(l.Uploads) != 1 || l.Uploads[0].ID != in.ID {
		t.Errorf("list = %+v, %v", l, err)
	}
	if l, err := e.svc.ListUploads(e.ctx, e.admin, "other/b"); err != nil || len(l.Uploads) != 1 || l.Uploads[0].ID != out.ID {
		t.Errorf("list by path = %+v, %v", l, err)
	}
	if err := ops["complete"](rw, in.ID); err != nil {
		t.Error(err)
	}
}

// TestConcurrentParts sends every part several times at once, as impatient
// clients do, and completes the session several times at once.
func TestConcurrentParts(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, func(o *service.Options) { o.MaxConcurrentUploads = 8 })
	const data = "0123456789abcdef"
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 16})
	parallel := func(f func() error) {
		t.Helper()
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if err := f(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	for n := 1; n <= 4; n++ {
		parallel(func() error { _, err := e.part(u.ID, n, data[4*(n-1):4*n]); return err })
	}
	parallel(func() error {
		o, created, err := e.complete(u.ID, data)
		if err == nil && (!created || o.Revision != 1) {
			err = fmt.Errorf("completion = %+v, %v", o, created)
		}
		return err
	})
	if e.content("f") != data || len(e.versions("f")) != 0 {
		t.Errorf("content = %q", e.content("f"))
	}
}

// TestLostPartsEndTheSession: a session whose parts are gone ends like an
// expired one instead of failing forever.
func TestLostPartsEndTheSession(t *testing.T) {
	t.Parallel()
	e := uploadEnv(t, nil)
	u := e.startUpload(api.CreateUploadRequest{Path: "f", Size: 8})
	if _, err := e.part(u.ID, 1, "abcd"); err != nil {
		t.Fatal(err)
	}
	// As after restoring a backup, which does not contain staged parts.
	if err := os.RemoveAll(filepath.Join(e.dataDir, "tmp", "parts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(e.dataDir, "tmp", "parts"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := e.part(u.ID, 2, "efgh")
	wantErr(t, err, service.ErrNotFound)
	if n := e.openUploads(); n != 0 {
		t.Errorf("the dead session still occupies a slot")
	}
}

func TestR2ResumableUpload(t *testing.T) {
	cfg := testutil.S3Config(t)
	cfg.UploadPartSize = 5 << 20
	ctx := context.Background()
	open := func(dir string) (*wire.Storage, *service.Service) {
		t.Helper()
		c := *cfg
		c.DataDir = dir
		st, err := wire.OpenConfiguredStorage(ctx, &c, nil)
		if err != nil {
			t.Fatal(err)
		}
		svc, err := wire.NewService(st, nil, nil, testOptions(func(o *service.Options) { o.MaxUpload, o.UploadPartSize = 64<<20, c.UploadPartSize }))
		if err != nil {
			t.Fatal(err)
		}
		return st, svc
	}
	dir := t.TempDir()
	st, svc := open(dir)
	admin := service.Principal{KeyID: "admin", Scope: api.ScopeAdmin}
	data := bytes.Repeat([]byte("0123456789abcdef"), 12<<20/16)
	u, err := svc.CreateUpload(ctx, admin, api.CreateUploadRequest{Path: "f", Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	put := func(svc *service.Service, n int) error {
		off := int64(n-1) * u.PartSize
		_, err := svc.PutUploadPart(ctx, admin, u.ID, service.UploadPartInput{Number: n, Body: bytes.NewReader(data[off : off+u.PartLength(n)]), ContentLength: -1})
		return err
	}
	if err := put(svc, 1); err != nil {
		t.Fatal(err)
	}
	// Nothing is staged on the local disk.
	files := 0
	_ = filepath.WalkDir(filepath.Join(dir, "tmp"), func(_ string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			files++
		}
		return nil
	})
	if files != 0 {
		t.Errorf("%d local files", files)
	}
	if _, err := svc.RunJanitor(ctx); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	st, svc = open(dir) // a restarted velad
	defer func() { _ = st.Close() }()
	for n := 2; n <= u.Parts(); n++ {
		if err := put(svc, n); err != nil {
			t.Fatal(err)
		}
	}
	o, created, err := svc.CompleteUpload(ctx, admin, u.ID, api.CompleteUploadRequest{SHA256: sha(string(data))})
	if err != nil || !created || o.Size != int64(len(data)) {
		t.Fatalf("complete = %+v, %v", o, err)
	}
	c, err := svc.Download(ctx, admin, "f")
	if err != nil {
		t.Fatal(err)
	}
	f, err := svc.OpenContent(c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if got, err := io.ReadAll(f); err != nil || !bytes.Equal(got, data) {
		t.Errorf("content differs: %d bytes, %v", len(got), err)
	}

	// A bucket lifecycle rule may abort the multipart upload underneath.
	u, err = svc.CreateUpload(ctx, admin, api.CreateUploadRequest{Path: "g", Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.DB.UploadByID(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Backend.(content.PartStore).AbortParts(ctx, row.BlobID, row.Token); err != nil {
		t.Fatal(err)
	}
	wantErr(t, put(svc, 1), service.ErrNotFound)
}
