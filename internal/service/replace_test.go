package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/service"
)

func (e *env) replace(from, to string) api.MoveResponse {
	e.t.Helper()
	out, err := e.svc.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: from, To: to, Replace: true})
	if err != nil {
		e.t.Fatalf("replace %s -> %s: %v", from, to, err)
	}
	return out
}

func (e *env) trash() []api.TrashEntry {
	e.t.Helper()
	l, err := e.svc.ListTrash(e.ctx, e.admin, service.TrashParams{})
	if err != nil {
		e.t.Fatal(err)
	}
	return l.Entries
}

func TestReplaceKeepsTheDestination(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	orig, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{
		Path: "notes/todo.md", Body: stringsReader("old"), ContentLength: -1, Visibility: ptr(api.Unlisted),
		Title: ptr("Todo"), Description: ptr("D"), Tags: &[]string{"work"}, Disposition: ptr(api.Attachment),
		ExpiresAt: api.Some(t0.Add(48 * time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := e.svc.CreateLink(e.ctx, e.admin, api.CreateLinkRequest{Path: "notes/todo.md", TTL: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "notes/todo.md", Path: "ln"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{
		Path: "notes/.todo.md.tmp", Body: stringsReader("new"), ContentLength: -1, Visibility: ptr(api.Public), Tags: &[]string{"tmp"},
	}); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)

	out := e.replace("notes/.todo.md.tmp", "notes/todo.md")
	if out.Moved != 1 || !out.Replaced || out.TrashID != "" || out.Object == nil {
		t.Fatalf("response = %+v", out)
	}
	o := *out.Object
	if o.ID != orig.ID || o.Revision != 2 || o.SHA256 != sha("new") || o.Size != 3 || o.ContentType != orig.ContentType ||
		o.Title != "Todo" || o.Description != "D" || len(o.Tags) != 1 || o.Tags[0] != "work" || o.Visibility != api.Unlisted ||
		o.Disposition != api.Attachment || !o.ExpiresAt.Equal(*orig.ExpiresAt) || !o.CreatedAt.Equal(orig.CreatedAt) || !o.UpdatedAt.Equal(e.clock.Now()) {
		t.Errorf("replaced object = %+v", o)
	}
	_, err = e.svc.Stat(e.ctx, e.admin, "notes/.todo.md.tmp")
	wantErr(t, err, service.ErrNotFound)
	if tr := e.trash(); len(tr) != 0 {
		t.Errorf("trash = %+v", tr)
	}
	vs := e.versions("notes/todo.md")
	if len(vs) != 1 || vs[0].SHA256 != sha("old") {
		t.Fatalf("versions = %+v", vs)
	}
	e.sweep()
	if a, b := e.content("notes/todo.md"), e.versionContent(vs[0].ID); a != "new" || b != "old" {
		t.Errorf("contents = %q, %q", a, b)
	}
	if n := e.countFiles("blobs"); n != 2 {
		t.Errorf("blobs = %d", n)
	}
	if got := e.content("ln"); got != "new" {
		t.Errorf("symlink = %q", got)
	}
	// The sweep advanced the clock past the link's hour.
	link, err = e.svc.CreateLink(e.ctx, e.admin, api.CreateLinkRequest{Path: "notes/todo.md", TTL: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	e.put("tmp", "newer", api.Private)
	e.replace("tmp", "notes/todo.md")
	c, err := e.svc.ResolveLink(e.ctx, link.ID, queryParam(*link.URL, "exp"), queryParam(*link.URL, "sig"))
	if err != nil || e.read(c) != "newer" {
		t.Errorf("signed link after the replace: %v", err)
	}
}

func TestReplaceWithoutDestinationIsAMove(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.put("a.txt", "a", api.Public)
	out := e.replace("a.txt", "dir/b.txt")
	if out.Replaced || out.Moved != 1 || out.Object.ID != a.ID || out.Object.Path != "dir/b.txt" || out.Object.Revision != 2 {
		t.Fatalf("move = %+v", out)
	}
	// A directory at the destination is a conflict, as for any move.
	e.put("c.txt", "c", api.Public)
	_, err := e.svc.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: "c.txt", To: "dir", Replace: true})
	wantErr(t, err, service.ErrPathConflict)
}

func TestMoveRevisions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("a.txt", "a", api.Public)
	e.put("a.txt", "aa", api.Public) // r2
	e.put("b.txt", "b", api.Public)
	move := func(req api.MoveRequest) (api.MoveResponse, error) {
		return e.svc.MoveWithPolicies(e.ctx, e.admin, req)
	}
	for name, tc := range map[string]struct {
		req     api.MoveRequest
		which   string
		current any
	}{
		"replace, from":   {api.MoveRequest{From: "a.txt", To: "b.txt", Replace: true, FromRevision: 1}, "from", int64(2)},
		"replace, to":     {api.MoveRequest{From: "a.txt", To: "b.txt", Replace: true, FromRevision: 2, ToRevision: 7}, "to", int64(1)},
		"overwrite, to":   {api.MoveRequest{From: "a.txt", To: "b.txt", Overwrite: true, ToRevision: 2}, "to", int64(1)},
		"plain, from":     {api.MoveRequest{From: "a.txt", To: "c.txt", FromRevision: 3}, "from", int64(2)},
		"missing, to":     {api.MoveRequest{From: "a.txt", To: "c.txt", ToRevision: 1}, "to", nil},
		"missing replace": {api.MoveRequest{From: "a.txt", To: "c.txt", Replace: true, ToRevision: 1}, "to", nil},
	} {
		_, err := move(tc.req)
		wantErr(t, err, service.ErrPreconditionFailed)
		var se *service.Error
		if !errors.As(err, &se) || se.Details["precondition"] != tc.which || se.Details["current_revision"] != tc.current {
			t.Errorf("%s: details = %+v", name, se.Details)
		}
	}
	for _, req := range []api.MoveRequest{
		{From: "a.txt", To: "b.txt", Replace: true, Overwrite: true},
		{From: "a/", To: "b/", Recursive: true, Replace: true},
		{From: "a/", To: "b/", Recursive: true, FromRevision: 1},
		{From: "a/", To: "b/", Recursive: true, ToRevision: 1},
		{From: "a.txt", To: "b.txt", FromRevision: -1},
	} {
		_, err := move(req)
		wantErr(t, err, service.ErrInvalidRequest)
	}
	// Nothing has moved so far.
	if e.content("a.txt") != "aa" || e.content("b.txt") != "b" {
		t.Fatal("a refused move changed something")
	}
	out, err := move(api.MoveRequest{From: "a.txt", To: "c.txt", FromRevision: 2})
	if err != nil || out.Object == nil || out.Object.Revision != 3 || out.Replaced {
		t.Fatalf("conditional move = %+v, %v", out, err)
	}
	out, err = move(api.MoveRequest{From: "c.txt", To: "b.txt", Replace: true, FromRevision: 3, ToRevision: 1})
	if err != nil || !out.Replaced || out.Object.Revision != 2 {
		t.Fatalf("conditional replace = %+v, %v", out, err)
	}
	// Requests without the new fields get the old response.
	out, err = move(api.MoveRequest{From: "b.txt", To: "a.txt"})
	if err != nil || out != (api.MoveResponse{Moved: 1}) {
		t.Errorf("plain move = %+v, %v", out, err)
	}
}

func TestReplaceRefusesSymlinks(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("a.txt", "a", api.Public)
	e.put("b.txt", "b", api.Public)
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "a.txt", Path: "ln.txt"}); err != nil {
		t.Fatal(err)
	}
	for _, req := range []api.MoveRequest{{From: "b.txt", To: "ln.txt", Replace: true}, {From: "ln.txt", To: "b.txt", Replace: true}, {From: "ln.txt", To: "a.txt", Replace: true}} {
		_, err := e.svc.MoveWithPolicies(e.ctx, e.admin, req)
		wantErr(t, err, service.ErrIsSymlink)
	}
	if e.content("a.txt") != "a" || e.content("b.txt") != "b" {
		t.Error("content written through a symlink")
	}
	// Without a destination it is a plain move, which symlinks allow.
	if out := e.replace("ln.txt", "moved.txt"); out.Object.Kind != api.KindSymlink {
		t.Errorf("moved symlink = %+v", out.Object)
	}
}

// TestReplaceKeepsTheHistoryOfTheSource: a key with rw must not be able to
// destroy content by moving its file over another one.
func TestReplaceKeepsTheHistoryOfTheSource(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, func(o *service.Options) { o.VersionLimit = 2 })
	rw := e.principal(api.ScopeRW, "")
	src := e.put("draft.txt", "one", api.Private)
	e.put("draft.txt", "two", api.Private)
	e.put("draft.txt", "three", api.Private)
	link, err := e.svc.CreateLink(e.ctx, e.admin, api.CreateLinkRequest{Path: "draft.txt", TTL: "720h"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "draft.txt", Path: "ln"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"A", "B", "C"} {
		e.put("final.txt", s, api.Public)
	}

	out, err := e.svc.MoveWithPolicies(e.ctx, rw, api.MoveRequest{From: "draft.txt", To: "final.txt", Replace: true})
	if err != nil || out.TrashID == "" || out.SymlinksAffected != 1 {
		t.Fatalf("replace = %+v, %v", out, err)
	}
	// The histories do not mix: the destination has its own versions only.
	vs := e.versions("final.txt")
	if len(vs) != 2 || vs[0].SHA256 != sha("C") || vs[1].SHA256 != sha("B") {
		t.Errorf("versions of the destination = %+v", vs)
	}
	e.sweep()
	tr := e.trash()
	if len(tr) != 1 || tr[0].ID != out.TrashID || tr[0].Object.ID != src.ID || tr[0].Object.SHA256 != sha("two") {
		t.Fatalf("trash = %+v", tr)
	}
	if _, err := e.svc.Restore(e.ctx, rw, out.TrashID, api.RestoreRequest{}); err != nil {
		t.Fatal(err)
	}
	vs = e.versions("draft.txt")
	if e.content("draft.txt") != "two" || len(vs) != 1 || e.versionContent(vs[0].ID) != "one" || e.content("final.txt") != "three" {
		t.Errorf("after the restore: %q, %+v, %q", e.content("draft.txt"), vs, e.content("final.txt"))
	}
	c, err := e.svc.ResolveLink(e.ctx, link.ID, queryParam(*link.URL, "exp"), queryParam(*link.URL, "sig"))
	if err != nil || e.read(c) != "two" || e.content("ln") != "two" {
		t.Errorf("link and symlink of the restored source: %v, %q", err, e.content("ln"))
	}
}

// TestReplaceIgnoresEmptyVersionsOfTheSource: a temporary file that was
// created empty and then filled leaves nothing behind.
func TestReplaceIgnoresEmptyVersionsOfTheSource(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "old", api.Public)
	e.put("tmp", "", api.Private)
	e.put("tmp", "new", api.Private)
	if out := e.replace("tmp", "doc.txt"); out.TrashID != "" || len(e.trash()) != 0 {
		t.Errorf("replace = %+v, trash = %+v", out, e.trash())
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 2 || e.content("doc.txt") != "new" {
		t.Errorf("blobs = %d, content = %q", n, e.content("doc.txt"))
	}
	refs, err := e.storage.DB.BlobRefs(e.ctx)
	if err != nil || len(refs) != 2 {
		t.Errorf("references = %+v, %v", refs, err)
	}
	// An empty destination is history like any other: a restore brings the
	// file back to exactly what it was.
	e.put("empty", "", api.Public)
	e.put("tmp", "x", api.Private)
	e.replace("tmp", "empty")
	if vs := e.versions("empty"); len(vs) != 1 || vs[0].Size != 0 {
		t.Errorf("versions = %+v", vs)
	}
}

func TestReplaceWithTheSameContent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "same", api.Public)
	e.put("tmp", "same", api.Private)
	out := e.replace("tmp", "doc.txt")
	if out.Object.Revision != 2 || len(e.versions("doc.txt")) != 0 {
		t.Errorf("replace = %+v, versions = %+v", out, e.versions("doc.txt"))
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 1 || e.content("doc.txt") != "same" {
		t.Errorf("blobs = %d", n)
	}
}

func TestReplaceContentType(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const png = "\x89PNG\r\n\x1a\n0000"
	for _, tc := range []struct{ name, path, set, want string }{
		{"the name decides", "a.md", "", "text/markdown; charset=utf-8"},
		{"set by hand", "b.md", "text/x-custom", "text/x-custom; charset=utf-8"},
		{"detected from content", "c", "", "image/png"},
		{"set by hand without extension", "d", "application/x-custom", "application/x-custom"},
	} {
		e.put(tc.path, "plain text", api.Public)
		if tc.set != "" {
			if _, err := e.svc.Patch(e.ctx, e.admin, tc.path, api.ObjectPatch{ContentType: api.Some(tc.set)}, 0); err != nil {
				t.Fatal(err)
			}
		}
		e.put("tmp", png, api.Private)
		if out := e.replace("tmp", tc.path); out.Object.ContentType != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, out.Object.ContentType, tc.want)
		}
	}
}

func TestReplaceScopesAndPrefixes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("docs/a", "a", api.Public)
	e.put("other/b", "b", api.Public)
	rw := e.principal(api.ScopeRW, "docs/")
	for _, req := range []api.MoveRequest{{From: "docs/a", To: "other/b", Replace: true}, {From: "other/b", To: "docs/a", Replace: true}} {
		_, err := e.svc.MoveWithPolicies(e.ctx, rw, req)
		wantErr(t, err, service.ErrForbidden)
	}
	_, err := e.svc.MoveWithPolicies(e.ctx, e.principal(api.ScopeRO, ""), api.MoveRequest{From: "docs/a", To: "other/b", Replace: true})
	wantErr(t, err, service.ErrForbidden)
}

// updateRacer runs a hook before each of the first write transactions,
// standing in for another client.
type updateRacer struct {
	service.Store
	race func(n int)
	n    int
}

func (r *updateRacer) Update(ctx context.Context, fn func(service.Writer) error) error {
	r.n++
	r.race(r.n)
	return r.Store.Update(ctx, fn)
}

// racing returns a sibling service that calls race before its n-th write.
func (e *env) racing(race func(n int)) *service.Service {
	svc := e.sibling(nil)
	service.DecorateStore(svc, func(real service.Store) service.Store { return &updateRacer{Store: real, race: race} })
	return svc
}

// TestReplaceDetectsTheTypeOfWhatItStores: a file that changes between the
// detection of its type and the transaction makes the move start over.
func TestReplaceDetectsTheTypeOfWhatItStores(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc", "text", api.Public)
	e.put("tmp", "more text", api.Private)
	racing := e.racing(func(n int) {
		if n == 1 {
			e.put("tmp", "\x89PNG\r\n\x1a\n0000", api.Private)
		}
	})
	out, err := racing.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: "tmp", To: "doc", Replace: true})
	if err != nil || out.Object.ContentType != "image/png" {
		t.Fatalf("replace = %+v, %v", out, err)
	}
	e.put("tmp", "0", api.Private)
	racing = e.racing(func(n int) { e.put("tmp", string(rune('a'+n)), api.Private) })
	_, err = racing.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: "tmp", To: "doc", Replace: true})
	wantErr(t, err, service.ErrConflict)
	if o, err := e.storage.DB.ObjectByPath(e.ctx, "tmp"); err != nil || o.Kind != domain.KindFile {
		t.Errorf("the source of a failed move = %+v, %v", o, err)
	}
}
