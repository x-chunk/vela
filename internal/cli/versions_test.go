package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

func TestVersionsCommands(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, s := range []string{"one", "two", "three"} {
		h.ok("put", h.file("doc.txt", s), "notes/doc.txt", "--force")
	}
	var l api.VersionList
	h.ok("versions", "ls", "notes/doc.txt", "--json").json(t, &l)
	if len(l.Versions) != 2 {
		t.Fatalf("versions = %+v", l)
	}
	oldest := l.Versions[1].ID
	if r := h.ok("versions", "ls", "notes/doc.txt"); !strings.Contains(r.stdout, oldest) || strings.Count(r.stdout, "\n") != 3 {
		t.Errorf("ls = %q", r.stdout)
	}

	// By ID, and by path for the newest one; the local name is the file's.
	if r := h.ok("versions", "get", strings.ToUpper(oldest), "-"); r.stdout != "one" {
		t.Errorf("get ID - = %q", r.stdout)
	}
	dir := filepath.Join(h.dir, "out")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.ok("versions", "get", "notes/doc.txt", dir)
	if b, err := os.ReadFile(filepath.Join(dir, "doc.txt")); err != nil || string(b) != "two" {
		t.Errorf("get PATH DIR = %q, %v", b, err)
	}
	if r := h.exec("", "versions", "get", "notes/doc.txt", dir); r.code != exitConflict {
		t.Errorf("get over a local file = %+v", r)
	}
	h.ok("versions", "get", oldest, filepath.Join(dir, "doc.txt"), "--force")
	if r := h.exec("", "versions", "get", oldest, "-", "--json"); r.code != exitUsage {
		t.Errorf("get - --json = %+v", r)
	}

	// Restoring the newest version undoes the last change, twice.
	h.ok("versions", "restore", "notes/doc.txt")
	if r := h.ok("cat", "notes/doc.txt"); r.stdout != "two" {
		t.Errorf("after the undo = %q", r.stdout)
	}
	h.ok("versions", "restore", "notes/doc.txt")
	if r := h.ok("cat", "notes/doc.txt"); r.stdout != "three" {
		t.Errorf("after the second undo = %q", r.stdout)
	}
	var o api.Object
	h.ok("versions", "restore", oldest, "--json").json(t, &o)
	if o.Path != "notes/doc.txt" || o.Size != 3 {
		t.Errorf("restore --json = %+v", o)
	}

	if r := h.exec("", "versions", "purge", "notes/doc.txt"); r.code != exitUsage {
		t.Errorf("purge without confirmation = %+v", r)
	}
	if r := h.exec("", "versions", "purge", oldest, "notes/doc.txt", "-y"); r.code != exitUsage {
		t.Errorf("purge of mixed arguments = %+v", r)
	}
	h.ok("versions", "ls", "notes/doc.txt", "--json").json(t, &l)
	h.ok("versions", "purge", l.Versions[0].ID, "-y")
	var res api.PurgeVersionsResponse
	h.ok("versions", "purge", "notes/doc.txt", "-y", "--json").json(t, &res)
	if res.Purged != 1 {
		t.Errorf("purged = %+v", res)
	}
	if r := h.ok("versions", "ls", "notes/doc.txt"); r.stdout != "" || !strings.Contains(r.stderr, "no previous versions") {
		t.Errorf("empty history = %+v", r)
	}
	for _, args := range [][]string{{"restore", "notes/doc.txt"}, {"get", "notes/doc.txt"}, {"ls", "missing"}, {"restore", oldest}} {
		if r := h.exec("", append([]string{"versions"}, args...)...); r.code != exitNotFound {
			t.Errorf("versions %v = %+v", args, r)
		}
	}
}

func TestVersionsAgainstAnOldServer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seed("doc.txt", "x", api.Public)
	legacyServer(t, h)
	h.unsupported("previous versions", "versions", "ls", "doc.txt")
	h.unsupported("previous versions", "versions", "restore", "doc.txt")
	h.unsupported("previous versions", "versions", "purge", "doc.txt", "-y")
}
