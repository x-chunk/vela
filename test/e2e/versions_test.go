//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"io"
	"testing"

	"go.xchunk.org/vela/api"
	velaclient "go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
)

// TestVersionsAndUploadsThroughNginx: a previous version is delivered by the
// same internal location as current content, and the parts of a resumable
// upload pass the proxy and end up as a blob that nginx can read.
func TestVersionsAndUploadsThroughNginx(t *testing.T) {
	ts := testutil.NewServer(t, testutil.WithAccel("/_blobs/"), testutil.WithServiceOptions(func(o *service.Options) { o.UploadPartSize = 1 << 20 }))
	n := startNginx(t, ts.HTTP.Listener.Addr().String(), ts.Storage.Blobs.Dir())
	c, err := velaclient.New(n.https, ts.AdminKey, velaclient.WithHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	upload(t, c, "a.txt", "previous", api.Public, api.Inline)
	data := bytes.Repeat([]byte("0123456789abcdef"), 5<<20/2/16) // two and a half parts
	s, err := c.StartUpload(ctx, "a.txt", velaclient.UploadOptions{Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	o, created, err := c.ResumeUpload(ctx, s.ID, bytes.NewReader(data), velaclient.ResumeOptions{})
	if err != nil || created {
		t.Fatalf("resumable upload = %+v, %v, %v", o, created, err)
	}
	if r := n.get("GET", n.https+"/a.txt"); r.status != 200 || r.body != string(data) || r.header.Get("ETag") != `"sha256:`+o.SHA256+`"` {
		t.Errorf("uploaded content through nginx: %d, %d bytes, %v", r.status, len(r.body), r.header)
	}

	l, err := c.ListVersions(ctx, "a.txt", velaclient.VersionOptions{})
	if err != nil || len(l.Versions) != 1 {
		t.Fatalf("versions = %+v, %v", l, err)
	}
	rc, _, err := c.DownloadVersion(ctx, l.Versions[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if b, err := io.ReadAll(rc); err != nil || string(b) != "previous" {
		t.Errorf("version through nginx = %q, %v", b, err)
	}
	r := n.get("GET", n.https+api.RouteVersions+"/"+l.Versions[0].ID+"/content", "Authorization", "Bearer "+ts.AdminKey)
	if vs := r.header.Values("Cache-Control"); len(vs) != 1 || vs[0] != "private, no-store" || r.header.Get("X-Accel-Redirect") != "" {
		t.Errorf("headers = %v", r.header)
	}
	// Without the key, nginx has no location that serves it.
	if r := n.get("GET", n.https+api.RouteVersions+"/"+l.Versions[0].ID+"/content"); r.status != 401 {
		t.Errorf("anonymous version = %d", r.status)
	}
}
