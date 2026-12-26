package service_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/service"
)

func (e *env) mkdir(path string) api.Folder {
	e.t.Helper()
	f, _, err := e.svc.CreateFolder(e.ctx, e.admin, path)
	if err != nil {
		e.t.Fatalf("mkdir %s: %v", path, err)
	}
	return f
}

func (e *env) list(lp service.ListParams) api.Listing {
	e.t.Helper()
	l, err := e.svc.List(e.ctx, e.admin, lp)
	if err != nil {
		e.t.Fatal(err)
	}
	return l
}

// tree lists every object, placeholders included, as one string.
func (e *env) tree() string {
	e.t.Helper()
	var out []string
	for _, o := range e.list(service.ListParams{Recursive: true, IncludePlaceholders: true}).Objects {
		out = append(out, o.Path)
	}
	return strings.Join(out, " ")
}

func names(l api.Listing) string {
	out := append([]string{}, l.Dirs...)
	for _, o := range l.Objects {
		out = append(out, o.Path)
	}
	return strings.Join(out, " ")
}

func TestEmptyFolder(t *testing.T) {
	t.Parallel()
	// Whatever new files are, a placeholder must never be served.
	e := newEnvWith(t, func(o *service.Options) { o.DefaultVisibility = api.Public })
	f, created, err := e.svc.CreateFolder(e.ctx, e.admin, "/docs/empty")
	if err != nil || !created || f != (api.Folder{Path: "docs/empty/", Explicit: true, Empty: true}) {
		t.Fatalf("mkdir = %+v, %v, %v", f, created, err)
	}
	if f, created, err = e.svc.CreateFolder(e.ctx, e.admin, "docs/empty/"); err != nil || created || !f.Explicit {
		t.Errorf("second mkdir = %+v, %v, %v", f, created, err)
	}
	if n := e.countFiles("blobs"); n != 1 {
		t.Errorf("blobs = %d", n)
	}

	// The parent shows the directory, which is itself empty but exists.
	if got := names(e.list(service.ListParams{Prefix: "docs/"})); got != "docs/empty/" {
		t.Errorf("parent = %q", got)
	}
	if l := e.list(service.ListParams{Prefix: "docs/empty/"}); names(l) != "" || !l.Exists {
		t.Errorf("the directory itself = %+v", l)
	}
	if l := e.list(service.ListParams{Prefix: "docs/missing/"}); names(l) != "" || l.Exists {
		t.Errorf("a missing directory = %+v", l)
	}
	if l := newEnv(t).list(service.ListParams{}); !l.Exists {
		t.Error("the root does not exist")
	}

	// The placeholder shows only on request.
	if got := names(e.list(service.ListParams{Recursive: true})); got != "" {
		t.Errorf("recursive = %q", got)
	}
	l := e.list(service.ListParams{Recursive: true, IncludePlaceholders: true})
	if len(l.Objects) != 1 || l.Objects[0].Path != "docs/empty/.velakeep" || !l.Objects[0].Placeholder || l.Objects[0].Size != 0 || l.Objects[0].URL != nil {
		t.Errorf("with placeholders = %+v", l.Objects)
	}
	// Filters are about objects: no directory matches through a placeholder.
	for _, lp := range []service.ListParams{
		{Visibilities: []api.Visibility{api.Private}}, {Kind: api.KindFile}, {Tags: api.TagFilter{{"x"}}},
		{Prefix: "docs/", Visibilities: []api.Visibility{api.Private, api.Public, api.Unlisted}},
	} {
		if l := e.list(lp); names(l) != "" || !l.Exists {
			t.Errorf("filtered %+v = %+v", lp, l)
		}
	}
	for name, err := range map[string]error{
		"stat":     second(e.svc.Stat(e.ctx, e.admin, "docs/empty/.velakeep")),
		"download": second(e.svc.Download(e.ctx, e.admin, "docs/empty/.velakeep")),
		"patch":    second(e.svc.Patch(e.ctx, e.admin, "docs/empty/.velakeep", api.ObjectPatch{Visibility: api.Some(api.Public)}, 0)),
		"move":     second(e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "docs/empty/.velakeep", To: "x"})),
		"delete":   second(e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "docs/empty/.velakeep"})),
		"link":     second(e.svc.CreateLink(e.ctx, e.admin, api.CreateLinkRequest{Path: "docs/empty/.velakeep"})),
		"versions": second(e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: "docs/empty/.velakeep"})),
		"public":   second(e.svc.ResolvePublic(e.ctx, "docs/empty/.velakeep")),
		"session":  second(e.svc.ResolvePublicFor(e.ctx, "docs/empty/.velakeep", &e.admin)),
	} {
		if !errors.Is(err, service.ErrNotFound) {
			t.Errorf("%s of the placeholder = %v", name, err)
		}
	}
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "docs/empty/.velakeep", Path: "ln"}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("symlink = %v", err)
	}
}

func second[T any](_ T, err error) error { return err }

func TestAnonymousVisitorsDoNotSeeEmptyFolders(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, func(o *service.Options) { o.DefaultVisibility = api.Public })
	e.put("docs/a.txt", "a", api.Public)
	before, err := e.svc.Index(e.ctx, "docs/")
	if err != nil {
		t.Fatal(err)
	}
	e.mkdir("docs/empty")
	e.mkdir("docs")
	e.mkdir("lonely")
	root, err := e.svc.Index(e.ctx, "")
	if err != nil || len(root.Dirs) != 1 || root.Dirs[0].Path != "docs/" || root.Dirs[0].Count != 1 {
		t.Errorf("root index = %+v, %v", root.Dirs, err)
	}
	after, err := e.svc.Index(e.ctx, "docs/")
	if err != nil || len(after.Dirs) != 0 || len(after.Files) != len(before.Files) {
		t.Errorf("index = %+v, %v", after, err)
	}
	for _, dir := range []string{"docs/empty", "lonely"} {
		if _, err := e.svc.Index(e.ctx, dir+"/"); !errors.Is(err, service.ErrNotFound) {
			t.Errorf("index of %s = %v", dir, err)
		}
		if _, err := e.svc.ResolvePublic(e.ctx, dir); !errors.Is(err, service.ErrNotFound) {
			t.Errorf("%s = %v", dir, err)
		}
	}
	d, err := e.svc.ShowDir(e.ctx, e.admin, "docs/empty/")
	if err != nil || d.Exists || d.ListedInParent {
		t.Errorf("policy view = %+v, %v", d, err)
	}
	// Signed-in pages list files and count them, and hide the placeholder.
	page, err := e.svc.IndexFor(e.ctx, "docs/", &e.admin)
	if err != nil || len(page.Files) != 1 || len(page.Dirs) != 0 {
		t.Errorf("session index = %+v, %v", page, err)
	}
}

func TestExplicitFolderOutlivesItsFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkdir("explicit")
	for _, dir := range []string{"explicit", "implicit"} {
		e.put(dir+"/a.txt", "a", api.Public)
	}
	if l := e.list(service.ListParams{Prefix: "explicit/"}); names(l) != "explicit/a.txt" {
		t.Errorf("listing = %q", names(l))
	}
	if f, err := e.svc.StatFolder(e.ctx, e.admin, "explicit"); err != nil || !f.Explicit || f.Empty {
		t.Errorf("folder = %+v, %v", f, err)
	}
	for _, dir := range []string{"explicit", "implicit"} {
		if _, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: dir + "/a.txt"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := names(e.list(service.ListParams{})); got != "explicit/" {
		t.Errorf("root = %q", got)
	}
	_, err := e.svc.StatFolder(e.ctx, e.admin, "implicit")
	wantErr(t, err, service.ErrNotFound)
	// The janitor and the collector leave the placeholder alone.
	e.sweep()
	if got := e.tree(); got != "explicit/.velakeep" {
		t.Errorf("tree = %q", got)
	}
	// mkdir on an implicit directory makes it explicit; it existed before.
	e.put("late/a.txt", "a", api.Public)
	if f, created, err := e.svc.CreateFolder(e.ctx, e.admin, "late"); err != nil || created || !f.Explicit || f.Empty {
		t.Errorf("mkdir of an implicit directory = %+v, %v, %v", f, created, err)
	}
}

func TestFolderConflictsAndPaths(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("file", "f", api.Public)
	e.mkdir("dir")
	for _, path := range []string{"file", "file/sub"} {
		_, _, err := e.svc.CreateFolder(e.ctx, e.admin, path)
		wantErr(t, err, service.ErrPathConflict)
	}
	// An empty directory blocks a file at its path, and the message names
	// the directory, not the hidden object.
	for _, op := range []func() error{
		func() error {
			_, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{Path: "dir", Body: stringsReader("x"), ContentLength: 1})
			return err
		},
		func() error { return second(e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "file", To: "dir"})) },
		func() error {
			return second(e.svc.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: "file", To: "dir", Replace: true}))
		},
	} {
		err := op()
		wantErr(t, err, service.ErrPathConflict)
		var se *service.Error
		if !errors.As(err, &se) || strings.Contains(se.Msg+fmt.Sprint(se.Details), api.PlaceholderName) || se.Details["conflicting_path"] != "dir/" {
			t.Errorf("conflict = %v %v", err, se.Details)
		}
	}
	_, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "dir"})
	wantErr(t, err, service.ErrInvalidRequest) // a directory needs recursive
	for _, path := range []string{"", "/", "a//b", "../x", "api/x", "x/.velakeep", ".velakeep/x", strings.Repeat("a/", 510) + "bcd"} {
		_, _, err := e.svc.CreateFolder(e.ctx, e.admin, path)
		wantErr(t, err, service.ErrInvalidPath)
	}
	if n := e.countFiles("blobs"); n != 2 {
		t.Errorf("blobs = %d", n)
	}
}

func TestRemoveFolder(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkdir("a")
	e.mkdir("a/b")
	e.put("c/x", "x", api.Public)
	for path, want := range map[string]error{"a": service.ErrNotEmpty, "c": service.ErrNotEmpty, "missing": service.ErrNotFound, "c/x": service.ErrNotFound} {
		wantErr(t, e.svc.RemoveFolder(e.ctx, e.admin, path), want)
	}
	for _, path := range []string{"a/b", "a"} {
		if err := e.svc.RemoveFolder(e.ctx, e.admin, path); err != nil {
			t.Fatal(err)
		}
	}
	wantErr(t, e.svc.RemoveFolder(e.ctx, e.admin, "a"), service.ErrNotFound)
	if got := e.tree(); got != "c/x" {
		t.Errorf("tree = %q", got)
	}
	l, err := e.svc.ListTrash(e.ctx, e.admin, service.TrashParams{IncludePlaceholders: true})
	if err != nil || len(l.Entries) != 0 {
		t.Errorf("trash = %+v, %v", l, err)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 1 {
		t.Errorf("blobs = %d", n)
	}
}

// TestRemoveFolderRace: a file that arrives while its directory is being
// removed is never lost, whichever comes first.
func TestRemoveFolderRace(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := range 20 {
		dir := fmt.Sprintf("d%d", i)
		e.mkdir(dir)
		var wg sync.WaitGroup
		var rmErr, putErr error
		wg.Go(func() { rmErr = e.svc.RemoveFolder(e.ctx, e.admin, dir) })
		wg.Go(func() {
			_, _, putErr = e.svc.Upload(e.ctx, e.admin, service.UploadInput{Path: dir + "/f", Body: stringsReader("x"), ContentLength: 1})
		})
		wg.Wait()
		if putErr != nil || rmErr != nil && !errors.Is(rmErr, service.ErrNotEmpty) {
			t.Fatalf("put = %v, rmdir = %v", putErr, rmErr)
		}
		if e.content(dir+"/f") != "x" {
			t.Fatal("the file is gone")
		}
	}
}

func TestMoveFolders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkdir("src")
	e.mkdir("src/empty")
	e.put("src/a.txt", "a", api.Public)
	move := func(from, to string, overwrite bool) (int, error) {
		return e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: from, To: to, Recursive: true, Overwrite: overwrite})
	}
	if n, err := move("src/", "dst/", false); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	if got := e.tree(); got != "dst/.velakeep dst/a.txt dst/empty/.velakeep" {
		t.Errorf("tree = %q", got)
	}
	// Merging into an existing directory: its placeholder is no conflict.
	e.mkdir("more/empty")
	e.mkdir("more/new")
	e.mkdir("more")
	if n, err := move("more/", "dst/", false); err != nil || n != 0 {
		t.Fatalf("merge = %d, %v", n, err)
	}
	if got := e.tree(); got != "dst/.velakeep dst/a.txt dst/empty/.velakeep dst/new/.velakeep" {
		t.Errorf("merged tree = %q", got)
	}
	// Up and down the same path, where new and old names overlap.
	if _, err := move("dst/", "", false); err != nil {
		t.Fatal(err)
	}
	if got := e.tree(); got != "a.txt empty/.velakeep new/.velakeep" {
		t.Errorf("tree in the root = %q", got)
	}
	e.mkdir("x/x")
	e.mkdir("x")
	if _, err := move("x/x/", "x/", false); err != nil {
		t.Fatal(err)
	}
	if got := e.tree(); got != "a.txt empty/.velakeep new/.velakeep x/.velakeep" {
		t.Errorf("tree after flattening = %q", got)
	}
	// An empty directory cannot take the place of a file.
	_, err := move("x/", "a.txt/", true)
	wantErr(t, err, service.ErrPathConflict)
	e.collectAfterGrace()
	refs, err := e.storage.DB.BlobRefs(e.ctx)
	if n := e.countFiles("blobs"); err != nil || n != len(refs) || n != 4 {
		t.Errorf("blobs = %d, references = %d, %v", n, len(refs), err)
	}
}

func TestTrashAndRestoreFolders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	build := func() {
		e.mkdir("top")
		e.mkdir("top/empty")
		e.mkdir("top/sub")
		e.put("top/sub/a.txt", "a", api.Public)
		e.put("top/b.txt", "b", api.Public)
	}
	const full = "top/.velakeep top/b.txt top/empty/.velakeep top/sub/.velakeep top/sub/a.txt"
	build()
	del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "top/", Recursive: true})
	if err != nil || del.Deleted != 2 || len(del.TrashIDs) != 5 {
		t.Fatalf("delete = %+v, %v", del, err)
	}
	if e.tree() != "" {
		t.Fatalf("tree = %q", e.tree())
	}
	if tr := e.trash(); len(tr) != 2 {
		t.Errorf("trash shows %d entries", len(tr))
	}
	// Restoring everything the deletion returned brings back the whole tree.
	for _, id := range del.TrashIDs {
		if _, err := e.svc.Restore(e.ctx, e.admin, id, api.RestoreRequest{}); err != nil && !errors.Is(err, service.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if got := e.tree(); got != full {
		t.Errorf("restored tree = %q", got)
	}

	// Restoring one file brings back the explicit directories above it.
	if _, err = e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "top/", Recursive: true}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range e.trash() {
		if entry.OriginalPath == "top/sub/a.txt" {
			if _, err := e.svc.Restore(e.ctx, e.principal(api.ScopeRW, "top/sub/"), entry.ID, api.RestoreRequest{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The key reaches top/sub/ only, so top/ itself stays implicit.
	if got := e.tree(); got != "top/sub/.velakeep top/sub/a.txt" {
		t.Errorf("tree after one restore = %q", got)
	}
	for _, entry := range e.trash() {
		if _, err := e.svc.Restore(e.ctx, e.admin, entry.ID, api.RestoreRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.tree(); got != "top/.velakeep top/b.txt top/sub/.velakeep top/sub/a.txt" {
		t.Errorf("tree after the other restore = %q", got)
	}
	// Elsewhere, only the file comes back.
	del, err = e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "top", Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	id := e.trash()[0].ID
	if _, err := e.svc.Restore(e.ctx, e.admin, id, api.RestoreRequest{Path: "elsewhere/f"}); err != nil || e.tree() != "elsewhere/f" {
		t.Errorf("restore elsewhere: %v, %q", err, e.tree())
	}
	// Purges count files too, and take the placeholders with them.
	res, err := e.svc.PurgeTrash(e.ctx, e.admin, nil)
	if err != nil || res.Purged != 1 {
		t.Errorf("purge = %+v, %v (of %+v)", res, err, del)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 1 {
		t.Errorf("blobs = %d", n)
	}
}

func TestDeletingOnlyEmptyFoldersLeavesNoTrash(t *testing.T) {
	t.Parallel()
	for _, purge := range []bool{false, true} {
		e := newEnv(t)
		e.mkdir("a")
		e.mkdir("a/b/c")
		del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "a/", Recursive: true, Purge: purge})
		if err != nil || del.Deleted != 0 || len(del.TrashIDs) != 0 || e.tree() != "" {
			t.Errorf("delete = %+v, %v, %q", del, err, e.tree())
		}
		e.collectAfterGrace()
		if n := e.countFiles("blobs"); n != 0 {
			t.Errorf("blobs = %d", n)
		}
	}
}

// TestForeignKeepFile: a file that a user called .velakeep, empty or not,
// has nothing to do with placeholders.
func TestForeignKeepFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("a/.velakeep", "", api.Public)
	e.put("b/.velakeep", "notes", api.Public)
	if got := names(e.list(service.ListParams{Recursive: true})); got != "a/.velakeep b/.velakeep" {
		t.Fatalf("listing = %q", got)
	}
	if r, err := e.svc.ResolvePublic(e.ctx, "a/.velakeep"); err != nil || r.Content == nil {
		t.Errorf("public = %+v, %v", r, err)
	}
	_, _, err := e.svc.CreateFolder(e.ctx, e.admin, "a")
	wantErr(t, err, service.ErrPathConflict)
	wantErr(t, e.svc.RemoveFolder(e.ctx, e.admin, "a"), service.ErrNotEmpty)

	// Writing such a file into an explicit directory works as if the
	// placeholder were not there, by every route.
	rename := func(to string) error { return second(e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "tmp", To: to})) }
	for i, write := range []func(string) error{
		func(p string) error {
			_, created, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{Path: p, Body: stringsReader("x"), ContentLength: 1, IfNoneMatch: true})
			if err == nil && !created {
				err = errors.New("not created")
			}
			return err
		},
		func(p string) error {
			return second(e.svc.Create(e.ctx, e.admin, api.CreateObjectRequest{Path: p, Content: "x"}))
		},
		func(p string) error { e.put("tmp", "x", api.Public); return rename(p) },
		func(p string) error {
			e.put("tmp", "x", api.Public)
			return second(e.svc.MoveWithPolicies(e.ctx, e.admin, api.MoveRequest{From: "tmp", To: p, Replace: true}))
		},
		func(p string) error {
			e.put("tree/.velakeep", "x", api.Public)
			return second(e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "tree/", To: api.ParentPrefix(p), Recursive: true}))
		},
		func(p string) error {
			_, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "b/.velakeep", Path: p})
			return err
		},
		func(p string) error {
			e.put("gone/.velakeep", "x", api.Public)
			del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "gone/.velakeep"})
			if err != nil {
				return err
			}
			return second(e.svc.Restore(e.ctx, e.admin, del.TrashIDs[0], api.RestoreRequest{Path: p}))
		},
	} {
		dir := fmt.Sprintf("dir%d", i)
		e.mkdir(dir)
		if err := write(dir + "/.velakeep"); err != nil {
			t.Errorf("write %d: %v", i, err)
			continue
		}
		if o := e.stat(dir + "/.velakeep"); o.Placeholder || o.Size == 0 {
			t.Errorf("write %d left %+v", i, o)
		}
	}
	// A moved placeholder gives way to such a file as well.
	e.mkdir("m")
	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "m/", To: "b/", Recursive: true}); err != nil || e.content("b/.velakeep") != "notes" {
		t.Errorf("move onto a user's file: %v", err)
	}
	e.collectAfterGrace()
	refs, err := e.storage.DB.BlobRefs(e.ctx)
	if n := e.countFiles("blobs"); err != nil || n != len(refs) {
		t.Errorf("blobs = %d, references = %d, %v", n, len(refs), err)
	}
}

func TestSymlinkTreeLeavesPlaceholdersOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkdir("src")
	e.mkdir("src/empty")
	req := api.CreateSymlinkRequest{Source: "src/", Path: "ln/", Recursive: true}
	_, err := e.svc.CreateSymlinkTree(e.ctx, e.admin, req)
	wantErr(t, err, service.ErrNotFound)
	e.put("src/a", "a", api.Public)
	if out, err := e.svc.CreateSymlinkTree(e.ctx, e.admin, req); err != nil || out.Created != 1 {
		t.Errorf("tree = %+v, %v", out, err)
	}
}

func TestFolderScopesAndPrefixes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkdir("docs/in")
	e.mkdir("other/secret")
	ro, rw := e.principal(api.ScopeRO, "docs/"), e.principal(api.ScopeRW, "docs/")
	_, _, err := e.svc.CreateFolder(e.ctx, ro, "docs/x")
	wantErr(t, err, service.ErrForbidden)
	wantErr(t, e.svc.RemoveFolder(e.ctx, ro, "docs/in"), service.ErrForbidden)
	for _, path := range []string{"other", "other/x", "docsx"} {
		_, _, err := e.svc.CreateFolder(e.ctx, rw, path)
		wantErr(t, err, service.ErrForbidden)
		wantErr(t, e.svc.RemoveFolder(e.ctx, rw, path), service.ErrForbidden)
		_, err = e.svc.StatFolder(e.ctx, rw, path)
		wantErr(t, err, service.ErrForbidden)
	}
	if f, err := e.svc.StatFolder(e.ctx, ro, "docs/in"); err != nil || !f.Explicit {
		t.Errorf("stat = %+v, %v", f, err)
	}
	// Above the prefix, the key sees the way to it and nothing else.
	if f, err := e.svc.StatFolder(e.ctx, ro, ""); err != nil || f.Empty {
		t.Errorf("root = %+v, %v", f, err)
	}
	l, err := e.svc.List(e.ctx, ro, service.ListParams{IncludePlaceholders: true})
	if err != nil || names(l) != "docs/" {
		t.Errorf("root listing = %+v, %v", l, err)
	}
	if err := e.svc.RemoveFolder(e.ctx, rw, "docs/in"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.CreateFolder(e.ctx, rw, "docs"); err != nil {
		t.Errorf("mkdir of the prefix itself = %v", err)
	}
	if o, err := e.storage.DB.PlaceholderAt(e.ctx, "docs/"); err != nil || o.Visibility != api.Private || o.Kind != domain.KindFile {
		t.Errorf("placeholder = %+v, %v", o, err)
	}
}
