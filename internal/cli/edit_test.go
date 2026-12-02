package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

// editorWrites returns an editor that records the buffer it was given and
// its initial content, then replaces the content with text.
func editorWrites(path, initial *string, text string) func(context.Context, io.Reader, bool, string, ...string) error {
	return func(_ context.Context, _ io.Reader, _ bool, _ string, args ...string) error {
		*path = args[len(args)-1]
		b, err := os.ReadFile(*path)
		if err != nil {
			return err
		}
		*initial = string(b)
		return os.WriteFile(*path, []byte(text), 0o600)
	}
}

func TestEditReplacesContentKeepingIdentity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.ok("new", "notes/a.md", "--content", "old\n", "--public", "--title", "A", "--content-type", "text/x-custom")
	var before api.Object
	h.ok("stat", "notes/a.md", "--json").json(t, &before)

	var buf, initial string
	h.run = editorWrites(&buf, &initial, "new\n")
	h.ok("edit", "notes/a.md", "-y")
	if initial != "old\n" || filepath.Base(buf) != "a.md" {
		t.Fatalf("editor got %q in %s", initial, buf)
	}
	if _, err := os.Stat(filepath.Dir(buf)); !os.IsNotExist(err) {
		t.Fatalf("temporary directory left behind: %v", err)
	}
	if r := h.ok("cat", "notes/a.md"); r.stdout != "new\n" {
		t.Fatalf("cat = %q", r.stdout)
	}
	var after api.Object
	h.ok("stat", "notes/a.md", "--json").json(t, &after)
	if after.ID != before.ID || after.Title != "A" || after.Visibility != api.Public ||
		after.ContentType != before.ContentType || after.Revision <= before.Revision {
		t.Fatalf("after edit = %+v, before = %+v", after, before)
	}
}

func TestEditConfirmation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seed("a.txt", "old", api.Private)
	var buf, initial string
	h.run = editorWrites(&buf, &initial, "yes")
	h.tty = true
	h.exec("y\n", "edit", "a.txt")
	if r := h.ok("cat", "a.txt"); r.stdout != "yes" {
		t.Fatalf("confirmed edit: cat = %q", r.stdout)
	}

	h.run = editorWrites(&buf, &initial, "declined")
	r := h.exec("n\n", "edit", "a.txt")
	if r.code != exitError || !strings.Contains(r.stderr, "aborted") || !strings.Contains(r.stderr, buf) {
		t.Fatalf("declined edit = %+v", r)
	}
	assertKept(t, buf, "declined")
	if r := h.ok("cat", "a.txt"); r.stdout != "yes" {
		t.Fatalf("declined edit uploaded: cat = %q", r.stdout)
	}

	// Without a terminal to ask on, -y is required and nothing is lost.
	h.tty = false
	h.run = editorWrites(&buf, &initial, "no tty")
	r = h.exec("", "edit", "a.txt")
	if r.code != exitUsage || !strings.Contains(r.stderr, "-y") || !strings.Contains(r.stderr, buf) {
		t.Fatalf("edit without a terminal = %+v", r)
	}
	assertKept(t, buf, "no tty")
}

func TestEditNothingToUpload(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seed("a.txt", "same", api.Private)
	var before api.Object
	h.ok("stat", "a.txt", "--json").json(t, &before)

	var buf, initial string
	h.run = editorWrites(&buf, &initial, "same")
	if r := h.ok("edit", "a.txt"); !strings.Contains(r.stderr, "no changes") {
		t.Fatalf("unchanged edit = %+v", r)
	}
	h.run = editorWrites(&buf, &initial, " \n")
	if r := h.exec("", "edit", "a.txt", "-y"); r.code != exitError || !strings.Contains(r.stderr, "empty") {
		t.Fatalf("emptied edit = %+v", r)
	}
	var after api.Object
	h.ok("stat", "a.txt", "--json").json(t, &after)
	if after.Revision != before.Revision {
		t.Fatalf("revision %d -> %d", before.Revision, after.Revision)
	}
}

// TestEditConflict covers a change on the server while the editor is open:
// the upload is refused instead of losing that change, and the user's
// version is kept for a manual merge.
func TestEditConflict(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seed("a.txt", "v1", api.Private)
	var buf string
	h.run = func(_ context.Context, _ io.Reader, _ bool, _ string, args ...string) error {
		buf = args[len(args)-1]
		h.seed("a.txt", "theirs", api.Private)
		return os.WriteFile(buf, []byte("mine"), 0o600)
	}
	r := h.exec("", "edit", "a.txt", "-y")
	if r.code != exitConflict || !strings.Contains(r.stderr, buf) || !strings.Contains(r.stderr, "vela put --force") {
		t.Fatalf("conflicting edit = %+v", r)
	}
	assertKept(t, buf, "mine")
	if r := h.ok("cat", "a.txt"); r.stdout != "theirs" {
		t.Fatalf("server change lost: cat = %q", r.stdout)
	}
}

func TestEditRefusesBeforeOpeningTheEditor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seed("bin.dat", "\x00\x01binary", api.Private)
	h.seed("latin1.txt", "caf\xe9", api.Private)
	h.seed("big.txt", strings.Repeat("b", 65<<10), api.Private)
	h.seed("target.txt", "t", api.Private)
	h.ok("ln", "target.txt", "link.txt")
	h.run = func(context.Context, io.Reader, bool, string, ...string) error {
		t.Error("the editor must not be opened")
		return nil
	}
	for _, tc := range []struct {
		path, want string
		code       int
	}{
		{"missing.txt", "vela new --edit", exitNotFound},
		{"bin.dat", "not a text file", exitError},
		{"latin1.txt", "not a text file", exitError},
		{"big.txt", "limit", exitError},
		{"link.txt", "vela edit target.txt", exitConflict},
	} {
		if r := h.exec("", "edit", tc.path, "-y"); r.code != tc.code || !strings.Contains(r.stderr, tc.want) {
			t.Errorf("edit %s = %+v", tc.path, r)
		}
	}
}

func assertKept(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("kept copy %s = %q, %v", path, b, err)
	}
	_ = os.RemoveAll(filepath.Dir(path))
}

func TestShellArg(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/tmp/vela-edit-1/a.md": "/tmp/vela-edit-1/a.md",
		"docs/my notes.md":      "'docs/my notes.md'",
		"it's.txt":              `'it'\''s.txt'`,
		"":                      "''",
	} {
		if got := shellArg(in); got != want {
			t.Errorf("shellArg(%q) = %s, want %s", in, got, want)
		}
	}
}
