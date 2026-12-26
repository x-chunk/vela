package cli

import (
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

func TestMvReplace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedTagged("doc.txt", "keep")
	var before, after api.Object
	h.ok("stat", "doc.txt", "--json").json(t, &before)
	h.seed("new.txt", "new", api.Public)
	if r := h.exec("", "mv", "new.txt", "doc.txt"); r.code != exitConflict || !strings.Contains(r.stderr, "--replace") {
		t.Errorf("mv onto a file = %+v", r)
	}
	if r := h.ok("mv", "--replace", "new.txt", "doc.txt"); !strings.Contains(r.stdout, "Replaced the content of doc.txt") {
		t.Errorf("mv --replace = %+v", r)
	}
	h.ok("stat", "doc.txt", "--json").json(t, &after)
	if after.ID != before.ID || len(after.Tags) != 1 || after.Visibility != api.Private || h.ok("cat", "doc.txt").stdout != "new" {
		t.Errorf("after = %+v", after)
	}
	h.ok("versions", "restore", "doc.txt")
	if got := h.ok("cat", "doc.txt").stdout; got != "doc.txt" {
		t.Errorf("restored = %q", got)
	}
	for _, args := range [][]string{{"--replace", "--force", "a", "b"}, {"--replace", "a/", "b/"}, {"--replace", "--by-tag", "x", "b/"}} {
		if r := h.exec("", append([]string{"mv"}, args...)...); r.code != exitUsage {
			t.Errorf("mv %v = %+v", args, r)
		}
	}
	h.seed("new.txt", "x", api.Public)
	legacyServer(t, h)
	h.unsupported("mv --replace", "mv", "--replace", "new.txt", "doc.txt")
	h.ok("mv", "new.txt", "other.txt")
}
