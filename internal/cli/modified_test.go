package cli

import (
	"os"
	"strings"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
)

func TestPutSendsTheModificationTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	f := h.file("doc.txt", "x")
	when := time.Date(2001, 2, 3, 4, 5, 6, 789_000_000, time.UTC)
	if err := os.Chtimes(f, when, when); err != nil {
		t.Fatal(err)
	}
	h.ok("put", f)
	var o api.Object
	h.ok("stat", "doc.txt", "--json").json(t, &o)
	if !o.ModifiedAt.Equal(when) {
		t.Fatalf("modified_at = %s", o.ModifiedAt)
	}
	if r := h.ok("stat", "doc.txt"); !strings.Contains(r.stdout, "Modified") {
		t.Errorf("stat = %s", r.stdout)
	}
	before := time.Now().Add(-time.Minute)
	if r := h.exec("piped", "put", "-", "stdin.txt"); r.code != 0 {
		t.Fatal(r)
	}
	h.ok("stat", "stdin.txt", "--json").json(t, &o)
	if o.ModifiedAt.Before(before) {
		t.Errorf("stdin modified_at = %s", o.ModifiedAt)
	}

	h.ok("meta", "doc.txt", "--modified", "2020-01-01T00:00:00Z", "--json").json(t, &o)
	if o.ModifiedAt.Year() != 2020 {
		t.Errorf("meta --modified = %s", o.ModifiedAt)
	}
	if r := h.exec("", "meta", "doc.txt", "--modified", "last week"); r.code != exitUsage {
		t.Errorf("bad --modified = %+v", r)
	}
	legacyServer(t, h)
	h.unsupported("modification times", "meta", "doc.txt", "--modified", "now")
	h.ok("put", f, "again.txt") // an old server ignores the header
}
