package cli

import (
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

func TestMkdirRmdir(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if r := h.ok("mkdir", "photos", "photos/2026/"); r.stdout != "Created photos/\nCreated photos/2026/\n" {
		t.Errorf("mkdir = %+v", r)
	}
	if r := h.ok("mkdir", "photos"); r.stdout != "" || !strings.Contains(r.stderr, "exists already") {
		t.Errorf("second mkdir = %+v", r)
	}
	if r := h.ok("ls"); r.stdout != "photos/\n" {
		t.Errorf("ls = %q", r.stdout)
	}
	if r := h.ok("ls", "-r"); r.stdout != "" {
		t.Errorf("ls -r = %q", r.stdout)
	}
	if r := h.ok("ls", "-r", "--placeholders"); r.stdout != "photos/.velakeep\nphotos/2026/.velakeep\n" {
		t.Errorf("ls -r --placeholders = %q", r.stdout)
	}
	if r := h.exec("", "stat", "photos/2026"); r.code != exitNotFound || !strings.Contains(r.stderr, "is a directory") {
		t.Errorf("stat of an empty directory = %+v", r)
	}
	if r := h.exec("", "rmdir", "photos"); r.code != exitConflict || !strings.Contains(r.stderr, "rm -r photos/") {
		t.Errorf("rmdir of a full directory = %+v", r)
	}
	h.ok("put", h.file("a.txt", "a"), "photos/2026/")
	h.ok("rm", "photos/2026/a.txt")
	if r := h.ok("ls", "photos/"); r.stdout != "2026/\n" {
		t.Errorf("after the last file is gone = %q", r.stdout)
	}
	h.ok("rmdir", "photos/2026", "photos")
	h.ok("mkdir", "x/y")
	if r := h.ok("rm", "-r", "-y", "x/"); !strings.Contains(r.stdout, "empty directories only") {
		t.Errorf("rm -r = %+v", r)
	}
	if r := h.ok("ls"); r.stdout != "" {
		t.Errorf("left over = %q", r.stdout)
	}
	var folders []api.Folder
	h.ok("mkdir", "j", "--json").json(t, &folders)
	if len(folders) != 1 || !folders[0].Explicit {
		t.Errorf("mkdir --json = %+v", folders)
	}
	for _, args := range [][]string{{"mkdir", "/"}, {"mkdir", "a//b"}, {"rmdir", "x/.velakeep"}, {"mkdir"}} {
		if r := h.exec("", args...); r.code != exitUsage {
			t.Errorf("%v = %+v", args, r)
		}
	}
	legacyServer(t, h)
	h.unsupported("empty directories", "mkdir", "z")
	h.unsupported("empty directories", "rmdir", "z")
}
