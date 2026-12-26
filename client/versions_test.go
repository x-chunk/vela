package client_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/testutil"
)

func TestVersions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := testutil.NewServer(t)
	c, err := client.New(ts.URL, ts.AdminKey)
	if err != nil {
		t.Fatal(err)
	}
	info, err := c.Info(ctx)
	if err != nil || !info.Features.Versions || info.Limits.MaxVersions != 50 || info.Limits.VersionRetention != "336h" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	for _, s := range []string{"one", "two", "three"} {
		if _, _, err := c.Upload(ctx, "docs/a b.txt", strings.NewReader(s), client.UploadOptions{Size: int64(len(s))}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := c.ListVersions(ctx, "/docs/a b.txt", client.VersionOptions{Limit: 1})
	if err != nil || len(page.Versions) != 1 || page.NextCursor == "" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	all, err := c.ListAllVersions(ctx, "docs/a b.txt")
	if err != nil || len(all.Versions) != 2 || all.NextCursor != "" {
		t.Fatalf("all = %+v, %v", all, err)
	}
	oldest := all.Versions[1]
	if v, err := c.StatVersion(ctx, oldest.ID); err != nil || *v != oldest {
		t.Errorf("stat = %+v, %v", v, err)
	}
	rc, dl, err := c.DownloadVersion(ctx, oldest.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "one" || dl.SHA256 != oldest.SHA256 || dl.Size != 3 {
		t.Errorf("download = %q, %+v", b, dl)
	}
	if _, err := c.RestoreVersion(ctx, oldest.ID, 1); !api.IsCode(err, api.CodePreconditionFailed) {
		t.Errorf("stale restore = %v", err)
	}
	o, err := c.RestoreVersion(ctx, oldest.ID, 3)
	if err != nil || o.SHA256 != oldest.SHA256 || o.Revision != 4 {
		t.Fatalf("restore = %+v, %v", o, err)
	}
	if err := c.PurgeVersion(ctx, all.Versions[0].ID); err != nil {
		t.Error(err)
	}
	if res, err := c.PurgeVersions(ctx, "docs/a b.txt"); err != nil || res.Purged != 1 {
		t.Errorf("purge = %+v, %v", res, err)
	}
}
