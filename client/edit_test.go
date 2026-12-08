package client_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/testutil"
)

func TestEditText(t *testing.T) {
	t.Parallel()
	ts := testutil.NewServer(t)
	c := newClient(t, ts)
	ctx := context.Background()
	o, _, err := c.Upload(ctx, "a.txt", strings.NewReader("one\ntwo\n"), client.UploadOptions{Size: 8, CreateOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.EditText(ctx, "a.txt", api.TextEditRequest{Edits: []api.TextEdit{{OldText: "two", NewText: "2"}}}, o.Revision)
	if err != nil || !res.Changed || res.Object.Revision != o.Revision+1 || res.Edits[0].StartLine != 2 {
		t.Fatalf("EditText = %+v, %v", res, err)
	}
	_, err = c.EditText(ctx, "a.txt", api.TextEditRequest{Edits: []api.TextEdit{{OldText: "two", NewText: "2"}}}, 0)
	if !api.IsCode(err, api.CodeEditNotFound) {
		t.Fatalf("EditText of missing text = %v; want edit_not_found", err)
	}
	r, _, err := c.Download(ctx, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if b, _ := io.ReadAll(r); string(b) != "one\n2\n" {
		t.Fatalf("content = %q", b)
	}
}

// TestEditTextRetries checks that only a conditional edit is retried: an
// unconditional retry after a lost response would apply the edits twice.
func TestEditTextRetries(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		ts := testutil.NewServer(t)
		srv, seen := truncating(t, ts.URL, 1, func(r *http.Request) bool { return r.Method == http.MethodPatch })
		c := fastClient(t, srv.URL, ts.AdminKey)
		ctx := context.Background()
		o, _, err := c.Upload(ctx, "a.txt", strings.NewReader("a\n"), client.UploadOptions{Size: 2, CreateOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		var rev int64
		if conditional {
			rev = o.Revision
		}
		_, err = c.EditText(ctx, "a.txt", api.TextEditRequest{Edits: []api.TextEdit{{OldText: "a", NewText: "aa"}}}, rev)
		switch {
		case !conditional && (err == nil || seen.Load() != 1):
			t.Errorf("unconditional edit: err = %v, attempts = %d; want one failed attempt", err, seen.Load())
		case conditional && (!api.IsCode(err, api.CodePreconditionFailed) || seen.Load() != 2):
			// The first attempt was applied; the retry finds the next
			// revision and fails its precondition instead of editing again.
			t.Errorf("conditional edit: err = %v, attempts = %d; want a retry failing If-Match", err, seen.Load())
		}
		got, err := c.Stat(ctx, "a.txt")
		if err != nil || got.Size != 3 {
			t.Errorf("after the edit: %+v, %v; want it applied once", got, err)
		}
	}
}
