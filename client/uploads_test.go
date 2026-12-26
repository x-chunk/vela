package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/store"
	"go.xchunk.org/vela/internal/testutil"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func smallParts(o *service.Options) { o.UploadPartSize = 1000 }

func uploadData() []byte { return bytes.Repeat([]byte("0123456789abcdef"), 300) } // 4800 bytes, 5 parts

func readAll(t *testing.T, c *client.Client, path string) []byte {
	t.Helper()
	rc, _, err := c.Download(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestResumeUpload(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t, testutil.WithServiceOptions(smallParts))
	c := newClient(t, ts)
	info, err := c.Info(ctx)
	if err != nil || !info.Features.ResumableUploads || info.Limits.UploadPartBytes != 1000 || info.Limits.UploadSessionTTL != "24h" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	data := uploadData()
	when := time.Date(2001, 2, 3, 4, 5, 6, 789_000_000, time.UTC)
	title := "Название"
	s, err := c.StartUpload(ctx, "/dir/a b.txt", client.UploadOptions{
		Size: int64(len(data)), Visibility: api.Public, Title: &title, Tags: []string{"x"}, ModifiedAt: &when, CreateOnly: true, ClientRef: "ref",
	})
	if err != nil {
		t.Fatal(err)
	}

	// The first process sends two parts and dies; its third part was only
	// half sent.
	sent := 0
	dying := newClient(t, ts, client.WithRetries(0), client.WithHTTPClient(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/parts/") {
			if sent++; sent == 3 {
				r.Body = io.NopCloser(io.MultiReader(io.LimitReader(r.Body, 500), failingReader{}))
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}))
	_, _, err = dying.ResumeUpload(ctx, s.ID, bytes.NewReader(data), client.ResumeOptions{})
	if err == nil || !client.Resumable(err) {
		t.Fatalf("interrupted upload = %v", err)
	}

	// The next one knows only the ID, or finds the session by its label.
	list, err := c.ListUploads(ctx, "dir/a b.txt")
	if err != nil || len(list) != 1 || list[0].ID != s.ID || list[0].ClientRef != "ref" || list[0].ReceivedParts != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	var progress []int64
	o, created, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(data), client.ResumeOptions{Progress: func(n int64) { progress = append(progress, n) }})
	if err != nil || !created || o.Path != "dir/a b.txt" || o.Title != title || !o.ModifiedAt.Equal(when) || o.Visibility != api.Public || o.SHA256 != sum(string(data)) {
		t.Fatalf("resumed = %+v, %v", o, err)
	}
	if len(progress) != 4 || progress[0] != 2000 || progress[3] != 4800 {
		t.Errorf("progress = %v", progress)
	}
	if !bytes.Equal(readAll(t, c, "dir/a b.txt"), data) {
		t.Error("content differs")
	}
	// Resuming a completed session returns the same result.
	again, created, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(nil), client.ResumeOptions{})
	if err != nil || !created || again.ID != o.ID || again.Revision != 1 {
		t.Errorf("completed session = %+v, %v", again, err)
	}
	if err := c.AbortUpload(ctx, s.ID); err != nil {
		t.Error(err)
	}
	if err := c.AbortUpload(ctx, s.ID); err != nil {
		t.Errorf("second abort = %v", err)
	}
	if _, err := c.GetUpload(ctx, s.ID); !api.IsCode(err, api.CodeNotFound) {
		t.Errorf("aborted session = %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("process died") }

// TestUploadSurvivesLostResponses drops the first response to every request
// after the server has handled it.
func TestUploadSurvivesLostResponses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t, testutil.WithServiceOptions(smallParts))
	seen := map[string]bool{}
	c := newClient(t, ts, client.WithHTTPClient(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(r)
		if key := r.Method + r.URL.Path; err == nil && !seen[key] {
			seen[key] = true
			_ = res.Body.Close()
			return nil, errors.New("connection reset")
		}
		return res, err
	})}))
	data := uploadData()
	s, err := c.StartUpload(ctx, "f", client.UploadOptions{Size: int64(len(data)), CreateOnly: true, SHA256: sum(string(data))})
	if err != nil {
		t.Fatal(err)
	}
	o, created, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(data), client.ResumeOptions{})
	if err != nil || !created || o.Revision != 1 {
		t.Fatalf("upload = %+v, %v, %v", o, created, err)
	}
	if !bytes.Equal(readAll(t, c, "f"), data) {
		t.Error("content differs")
	}
}

// TestResumeUploadFollowsTheServer: with synchronous=NORMAL a power failure
// can undo the record of parts that were already acknowledged.
func TestResumeUploadFollowsTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t, testutil.WithServiceOptions(smallParts))
	data := uploadData()
	var before domain.Upload
	step := 0
	c := newClient(t, ts, client.WithHTTPClient(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		id := strings.Split(strings.TrimPrefix(r.URL.Path, api.RouteUploads+"/"), "/")[0]
		if strings.HasSuffix(r.URL.Path, "/parts/2") && step == 0 {
			step = 1
			var err error
			if before, err = ts.Storage.DB.UploadByID(ctx, id); err != nil {
				t.Error(err)
			}
		}
		if strings.HasSuffix(r.URL.Path, "/parts/4") && step == 1 {
			step = 2
			err := ts.Storage.DB.Update(ctx, func(tx *store.Tx) error {
				if err := tx.DeleteUpload(ctx, id); err != nil {
					return err
				}
				return tx.InsertUpload(ctx, before)
			})
			if err != nil {
				t.Error(err)
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}))
	s, err := c.StartUpload(ctx, "f", client.UploadOptions{Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(data), client.ResumeOptions{}); err != nil || step != 2 {
		t.Fatalf("upload = %v (step %d)", err, step)
	}
	if !bytes.Equal(readAll(t, c, "f"), data) {
		t.Error("content differs")
	}
}

func TestResumeUploadFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t, testutil.WithServiceOptions(func(o *service.Options) { smallParts(o); o.MaxUploadSessions = 1 }))
	c := newClient(t, ts)
	data := uploadData()
	s, err := c.StartUpload(ctx, "f", client.UploadOptions{Size: int64(len(data)), SHA256: sum(string(data)), CreateOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(data)
	changed[0]++
	for name, src := range map[string][]byte{"changed": changed, "shorter": data[:100]} {
		if _, _, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(src), client.ResumeOptions{}); !errors.Is(err, client.ErrSourceChanged) || client.Resumable(err) {
			t.Errorf("%s source = %v", name, err)
		}
	}
	if _, err := c.StartUpload(ctx, "g", client.UploadOptions{Size: 1}); !api.IsCode(err, api.CodeTooManyUploads) || !client.Resumable(err) {
		t.Errorf("session beyond the limit = %v", err)
	}
	if _, _, err := c.Upload(ctx, "f", strings.NewReader("x"), client.UploadOptions{Size: 1}); err != nil {
		t.Fatal(err)
	}
	_, _, err = c.ResumeUpload(ctx, s.ID, bytes.NewReader(data), client.ResumeOptions{})
	if !api.IsCode(err, api.CodeAlreadyExists) || client.Resumable(err) {
		t.Errorf("CreateOnly over a file = %v", err)
	}
	if _, _, err := c.ResumeUpload(ctx, "01jb6z00000000000000000000", bytes.NewReader(data), client.ResumeOptions{}); !api.IsCode(err, api.CodeNotFound) || client.Resumable(err) {
		t.Errorf("unknown session = %v", err)
	}
}
