package service_test

import (
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
)

func (e *env) stat(path string) api.Object {
	e.t.Helper()
	o, err := e.svc.Stat(e.ctx, e.admin, path)
	if err != nil {
		e.t.Fatalf("stat %s: %v", path, err)
	}
	return o
}

func (e *env) putAt(path, content string, modified time.Time) api.Object {
	e.t.Helper()
	o, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{Path: path, Body: stringsReader(content), ContentLength: -1, ModifiedAt: &modified})
	if err != nil {
		e.t.Fatal(err)
	}
	return o
}

func TestModifiedAtFollowsTheContent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	past := time.Date(2001, 2, 3, 4, 5, 6, 789_654_321, time.UTC)
	want := past.Truncate(time.Millisecond)
	o := e.putAt("doc.txt", "one", past)
	if !o.ModifiedAt.Equal(want) || !o.UpdatedAt.Equal(t0) || !o.CreatedAt.Equal(t0) {
		t.Fatalf("uploaded = %+v", o)
	}

	// Metadata, renames, the trash and a restore leave it alone.
	e.clock.Advance(time.Hour)
	if _, err := e.svc.Patch(e.ctx, e.admin, "doc.txt", api.ObjectPatch{Tags: api.Some([]string{"x"})}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "doc.txt", To: "a/doc.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "a/", To: "b/", Recursive: true}); err != nil {
		t.Fatal(err)
	}
	del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "b/doc.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if tr := e.trash(); !tr[0].Object.ModifiedAt.Equal(want) {
		t.Errorf("in the trash = %+v", tr[0].Object)
	}
	if _, err := e.svc.Restore(e.ctx, e.admin, del.TrashIDs[0], api.RestoreRequest{Path: "doc.txt"}); err != nil {
		t.Fatal(err)
	}
	if o = e.stat("doc.txt"); !o.ModifiedAt.Equal(want) || !o.UpdatedAt.Equal(e.clock.Now()) {
		t.Errorf("after metadata changes = %+v", o)
	}

	// New content without a time is modified now; its version keeps the old.
	o = e.put("doc.txt", "two", api.Public)
	if !o.ModifiedAt.Equal(e.clock.Now()) {
		t.Errorf("overwritten = %+v", o)
	}
	vs := e.versions("doc.txt")
	if !vs[0].ModifiedAt.Equal(want) {
		t.Errorf("version = %+v", vs[0])
	}
	e.clock.Advance(time.Hour)
	o, err = e.svc.RestoreVersion(e.ctx, e.admin, vs[0].ID, 0)
	if err != nil || !o.ModifiedAt.Equal(want) || !o.UpdatedAt.Equal(e.clock.Now()) {
		t.Errorf("restored version = %+v, %v", o, err)
	}
	res, err := e.svc.EditText(e.ctx, e.admin, "doc.txt", api.TextEditRequest{Edits: []api.TextEdit{{OldText: "one", NewText: "1"}}}, 0)
	if err != nil || !res.Object.ModifiedAt.Equal(e.clock.Now()) {
		t.Errorf("edited = %+v, %v", res.Object, err)
	}
}

func TestReplaceTakesTheModificationTime(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "old", api.Public)
	first, second := t0.Add(-48*time.Hour), t0.Add(-24*time.Hour)
	e.putAt("tmp", "draft", first)
	e.putAt("tmp", "new", second)
	out := e.replace("tmp", "doc.txt")
	if !out.Object.ModifiedAt.Equal(second) {
		t.Errorf("replaced = %+v", out.Object)
	}
	if tr := e.trash(); len(tr) != 1 || !tr[0].Object.ModifiedAt.Equal(first) {
		t.Errorf("history of the source = %+v", tr)
	}
}

func TestPatchModifiedAt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "x", api.Public)
	e.clock.Advance(time.Minute)
	set := func(v api.Optional[time.Time]) (api.Object, error) {
		return e.svc.Patch(e.ctx, e.admin, "doc.txt", api.ObjectPatch{ModifiedAt: v}, 0)
	}
	// The future is fine: it is the client's clock.
	future := t0.Add(1000*time.Hour + 5*time.Millisecond)
	o, err := set(api.Some(future))
	if err != nil || !o.ModifiedAt.Equal(future) || o.Revision != 2 || len(e.versions("doc.txt")) != 0 {
		t.Fatalf("set = %+v, %v", o, err)
	}
	if o, err = set(api.Null[time.Time]()); err != nil || !o.ModifiedAt.Equal(e.clock.Now()) {
		t.Errorf("reset = %+v, %v", o, err)
	}
	_, err = set(api.Some(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)))
	wantErr(t, err, service.ErrInvalidRequest)
}

func TestSymlinkModifiedAtIsTheTargets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	when := t0.Add(-time.Hour)
	e.putAt("docs/a.txt", "x", when)
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "docs/a.txt", Path: "ln/a"}); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	// Rewriting the symlink row must not freeze the target's time on it.
	if _, err := e.svc.Patch(e.ctx, e.admin, "ln/a", api.ObjectPatch{Title: api.Some("t")}, 0); err != nil {
		t.Fatal(err)
	}
	if o := e.stat("ln/a"); !o.ModifiedAt.Equal(when) {
		t.Errorf("symlink = %+v", o)
	}
	_, err := e.svc.Patch(e.ctx, e.admin, "ln/a", api.ObjectPatch{ModifiedAt: api.Some(t0)}, 0)
	wantErr(t, err, service.ErrInvalidRequest)
	// A key that cannot see the target must not learn when it changed.
	o, err := e.svc.Stat(e.ctx, e.principal(api.ScopeRO, "ln/"), "ln/a")
	if err != nil || !o.ModifiedAt.Equal(e.clock.Now()) {
		t.Errorf("symlink out of the prefix = %+v, %v", o, err)
	}
	if _, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "docs/a.txt", Purge: true}); err != nil {
		t.Fatal(err)
	}
	if o := e.stat("ln/a"); !o.ModifiedAt.Equal(e.clock.Now()) {
		t.Errorf("broken symlink = %+v", o)
	}
}
