package client_test

import (
	"context"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/testutil"
)

func TestMoveReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := newClient(t, testutil.NewServer(t))
	if info, err := c.Info(ctx); err != nil || !info.Features.MoveReplace {
		t.Fatalf("info = %+v, %v", info, err)
	}
	for _, p := range []string{"doc", "tmp"} {
		if _, _, err := c.Upload(ctx, p, strings.NewReader(p), client.UploadOptions{Size: 3}); err != nil {
			t.Fatal(err)
		}
	}
	req := api.MoveRequest{From: "tmp", To: "doc", Replace: true, FromRevision: 1, ToRevision: 2}
	if _, err := c.Move(ctx, req); !api.IsCode(err, api.CodePreconditionFailed) {
		t.Fatalf("stale replace = %v", err)
	}
	req.ToRevision = 1
	res, err := c.Move(ctx, req)
	if err != nil || !res.Replaced || res.Object.Path != "doc" || res.Object.Revision != 2 || res.Object.SHA256 != sum("tmp") {
		t.Fatalf("replace = %+v, %v", res, err)
	}
}
