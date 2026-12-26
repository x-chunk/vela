package client_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/testutil"
)

func TestFolders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t)
	c := newClient(t, ts)
	if info, err := c.Info(ctx); err != nil || !info.Features.EmptyDirs {
		t.Fatalf("info = %+v, %v", info, err)
	}
	f, created, err := c.CreateFolder(ctx, "/docs/a b")
	if err != nil || !created || f.Path != "docs/a b/" {
		t.Fatalf("create = %+v, %v, %v", f, created, err)
	}
	if _, created, err = c.CreateFolder(ctx, "docs/a b/"); err != nil || created {
		t.Errorf("second create = %v, %v", created, err)
	}
	for prefix, want := range map[string]bool{"docs/a b/": true, "docs/x/": false} {
		if l, err := c.ListAll(ctx, client.ListOptions{Prefix: prefix}); err != nil || l.Exists != want {
			t.Errorf("list %q = %+v, %v", prefix, l, err)
		}
	}
	l, err := c.ListAll(ctx, client.ListOptions{Recursive: true, IncludePlaceholders: true})
	if err != nil || len(l.Objects) != 1 || !l.Objects[0].Placeholder {
		t.Errorf("placeholders = %+v, %v", l, err)
	}
	if err := c.RemoveFolder(ctx, "docs"); !api.IsCode(err, api.CodeDirNotEmpty) {
		t.Errorf("remove = %v", err)
	}

	// Lost responses are invisible to the caller.
	lost := map[string]bool{}
	flaky := newClient(t, ts, client.WithHTTPClient(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		res, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && !lost[r.Method] {
			lost[r.Method] = true
			_ = res.Body.Close()
			return nil, errors.New("connection reset")
		}
		return res, err
	})}))
	if _, created, err := flaky.CreateFolder(ctx, "new"); err != nil || !created {
		t.Errorf("create with a lost response = %v, %v", created, err)
	}
	if err := flaky.RemoveFolder(ctx, "new"); err != nil {
		t.Errorf("remove with a lost response = %v", err)
	}
	if _, err := c.GetFolder(ctx, "new"); !api.IsCode(err, api.CodeNotFound) {
		t.Errorf("removed folder = %v", err)
	}
	if err := c.RemoveFolder(ctx, "new"); !api.IsCode(err, api.CodeNotFound) {
		t.Errorf("remove of a missing folder = %v", err)
	}
	if _, _, err := c.Upload(ctx, "docs/a b/f", strings.NewReader("x"), client.UploadOptions{Size: 1}); err != nil {
		t.Fatal(err)
	}
	if f, err := c.GetFolder(ctx, "docs/a b"); err != nil || f.Empty || !f.Explicit {
		t.Errorf("folder with a file = %+v, %v", f, err)
	}
}
