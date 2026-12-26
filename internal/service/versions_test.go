package service_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/store"
)

func (e *env) versions(path string) []api.Version {
	e.t.Helper()
	l, err := e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: path})
	if err != nil {
		e.t.Fatalf("versions of %s: %v", path, err)
	}
	return l.Versions
}

func (e *env) content(path string) string {
	e.t.Helper()
	c, err := e.svc.Download(e.ctx, e.admin, path)
	if err != nil {
		e.t.Fatalf("download %s: %v", path, err)
	}
	return e.read(c)
}

func (e *env) versionContent(id string) string {
	e.t.Helper()
	c, err := e.svc.DownloadVersion(e.ctx, e.admin, id)
	if err != nil {
		e.t.Fatalf("download version %s: %v", id, err)
	}
	return e.read(c)
}

// sweep runs everything that may delete content: a janitor pass to which every
// blob is old enough to be an orphan, and the collector after the grace
// period. The versions' own retention is longer than the time that passes.
func (e *env) sweep() {
	e.t.Helper()
	// Files carry the real time, which is ahead of the fake clock; the
	// orphan search would skip them as too young.
	old := e.clock.Now().Add(-24 * time.Hour)
	err := filepath.WalkDir(filepath.Join(e.dataDir, "blobs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.clock.Advance(3 * time.Hour)
	if r, err := e.svc.RunJanitor(e.ctx); err != nil || r.Err() != nil {
		e.t.Fatal(err, r.Err())
	}
	e.collectAfterGrace()
}

// TestSweepFindsOrphans keeps sweep honest: it does delete a blob without an
// owner, so the tests that rely on it prove something.
func TestSweepFindsOrphans(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "one", api.Public)
	c, err := e.svc.Download(e.ctx, e.admin, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.storage.DB.Update(e.ctx, func(tx *store.Tx) error { return tx.DeleteObject(e.ctx, c.Object.ID) }); err != nil {
		t.Fatal(err)
	}
	e.sweep()
	if n := e.countFiles("blobs"); n != 0 {
		t.Fatalf("the orphan survived: %d blobs", n)
	}
}

func TestOverwriteKeepsVersions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first := e.put("doc.txt", "one", api.Public)
	e.clock.Advance(time.Minute)
	e.put("doc.txt", "two", api.Public)
	replaced := e.clock.Now()
	e.clock.Advance(time.Minute)
	e.put("doc.txt", "three", api.Public)

	vs := e.versions("doc.txt")
	if len(vs) != 2 || vs[0].SHA256 != sha("two") || vs[1].SHA256 != sha("one") {
		t.Fatalf("versions = %+v", vs)
	}
	v := vs[1]
	if v.ObjectID != first.ID || v.Path != "doc.txt" || v.Size != 3 || v.ContentType != first.ContentType ||
		!v.ReplacedAt.Equal(replaced) || !v.PurgeAt.Equal(replaced.Add(14*api.Day)) {
		t.Errorf("version = %+v", v)
	}
	// Neither the orphan search nor the collector may touch their content.
	e.sweep()
	if a, b := e.versionContent(vs[1].ID), e.versionContent(vs[0].ID); a != "one" || b != "two" {
		t.Errorf("version contents = %q, %q", a, b)
	}
}

func TestRewritingTheSameBytesAddsNoVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.put("doc.txt", "same", api.Public)
	b := e.put("doc.txt", "same", api.Public)
	if vs := e.versions("doc.txt"); len(vs) != 0 {
		t.Fatalf("versions = %+v", vs)
	}
	// Everything else about the overwrite is as before.
	if b.Revision != a.Revision+1 {
		t.Errorf("revision = %d", b.Revision)
	}
	e.sweep()
	if n := e.countFiles("blobs"); n != 1 || e.content("doc.txt") != "same" {
		t.Errorf("blobs = %d, content = %q", n, e.content("doc.txt"))
	}
}

func TestVersionLimit(t *testing.T) {
	t.Parallel()
	e := newEnvWith(t, func(o *service.Options) { o.VersionLimit = 2 })
	for i := range 6 {
		e.put("doc.txt", fmt.Sprint("content ", i), api.Public)
	}
	// The limit holds right after the write, without a janitor pass.
	vs := e.versions("doc.txt")
	if len(vs) != 2 || vs[0].SHA256 != sha("content 4") || vs[1].SHA256 != sha("content 3") {
		t.Fatalf("versions = %+v", vs)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 3 {
		t.Errorf("blobs = %d, want the current content and two versions", n)
	}

	unlimited := newEnvWith(t, func(o *service.Options) { o.VersionLimit = api.VersionsUnlimited })
	for i := range 60 {
		unlimited.put("doc.txt", fmt.Sprint("content ", i), api.Public)
	}
	if vs := unlimited.versions("doc.txt"); len(vs) != 59 {
		t.Errorf("unlimited history holds %d versions", len(vs))
	}

	if _, err := e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: "doc.txt", Limit: 1001}); err == nil {
		t.Error("oversized page accepted")
	}
}

func TestVersionPagination(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := range 6 {
		e.put("doc.txt", fmt.Sprint(i), api.Public)
	}
	var got []string
	vp := service.VersionParams{Path: "doc.txt", Limit: 2}
	for pages := 0; ; pages++ {
		l, err := e.svc.ListVersions(e.ctx, e.admin, vp)
		if err != nil || pages > 3 {
			t.Fatal(pages, err)
		}
		for _, v := range l.Versions {
			got = append(got, e.versionContent(v.ID))
		}
		if vp.Cursor = l.NextCursor; vp.Cursor == "" {
			break
		}
	}
	if s := strings.Join(got, ""); s != "43210" {
		t.Errorf("pages = %q", s)
	}
	_, err := e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: "doc.txt", Cursor: "eA"})
	wantErr(t, err, service.ErrInvalidRequest)
}

func TestVersionsDisabled(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "one", api.Public)
	e.put("doc.txt", "two", api.Public)
	off := e.sibling(func(o *service.Options) { o.VersionLimit = api.VersionsOff })
	if _, _, err := off.Upload(e.ctx, e.admin, service.UploadInput{Path: "doc.txt", Body: stringsReader("three"), ContentLength: -1}); err != nil {
		t.Fatal(err)
	}
	// Existing versions stay until they age out; "two" was not kept.
	vs := e.versions("doc.txt")
	if len(vs) != 1 || vs[0].SHA256 != sha("one") {
		t.Fatalf("versions = %+v", vs)
	}
	// Restoring is reversible even now: the current content is kept.
	if _, err := off.RestoreVersion(e.ctx, e.admin, vs[0].ID, 0); err != nil {
		t.Fatal(err)
	}
	vs = e.versions("doc.txt")
	if len(vs) != 1 || vs[0].SHA256 != sha("three") || e.content("doc.txt") != "one" {
		t.Fatalf("after the restore: %+v, %q", vs, e.content("doc.txt"))
	}
	info := off.Info(e.admin)
	if !info.Features.Versions || info.Limits.MaxVersions != api.VersionsOff {
		t.Errorf("info = %+v", info)
	}
}

func TestRestoreVersionKeepsTheFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	orig, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{
		Path: "doc", Body: stringsReader("<html><p>one"), ContentLength: -1, Visibility: ptr(api.Private),
		Title: ptr("Title"), Tags: &[]string{"keep"}, Disposition: ptr(api.Attachment),
	})
	if err != nil || !strings.HasPrefix(orig.ContentType, "text/html") {
		t.Fatal(orig, err)
	}
	link, err := e.svc.CreateLink(e.ctx, e.admin, api.CreateLinkRequest{Path: "doc"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "doc", Path: "ln"}); err != nil {
		t.Fatal(err)
	}
	e.put("doc", "plain two", api.Unlisted)
	v := e.versions("doc")[0]
	e.clock.Advance(time.Minute)

	_, err = e.svc.RestoreVersion(e.ctx, e.admin, v.ID, 1)
	wantErr(t, err, service.ErrPreconditionFailed)
	o, err := e.svc.RestoreVersion(e.ctx, e.admin, v.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if o.ID != orig.ID || o.SHA256 != orig.SHA256 || o.Size != orig.Size || o.ContentType != orig.ContentType {
		t.Errorf("restored content = %+v", o)
	}
	// Metadata is the file's current one, not a snapshot of the version's.
	if o.Visibility != api.Unlisted || o.Title != "Title" || len(o.Tags) != 1 || o.Disposition != api.Attachment || o.Revision != 3 {
		t.Errorf("restored metadata = %+v", o)
	}
	if !o.UpdatedAt.Equal(e.clock.Now()) {
		t.Errorf("updated_at = %s", o.UpdatedAt)
	}
	c, err := e.svc.ResolveLink(e.ctx, link.ID, queryParam(*link.URL, "exp"), queryParam(*link.URL, "sig"))
	if err != nil || e.read(c) != "<html><p>one" {
		t.Errorf("signed link after the restore: %v", err)
	}
	if got := e.content("ln"); got != "<html><p>one" {
		t.Errorf("symlink after the restore = %q", got)
	}
	// The restore is reversible: what it replaced is now the only version.
	vs := e.versions("doc")
	if len(vs) != 1 || vs[0].SHA256 != sha("plain two") {
		t.Fatalf("versions = %+v", vs)
	}
	e.sweep()
	if _, err := e.svc.RestoreVersion(e.ctx, e.admin, vs[0].ID, 0); err != nil || e.content("doc") != "plain two" {
		t.Errorf("undo: %v, %q", err, e.content("doc"))
	}
	// The version that was restored first is current content no longer kept
	// under its old ID.
	_, err = e.svc.RestoreVersion(e.ctx, e.admin, v.ID, 0)
	wantErr(t, err, service.ErrNotFound)
}

func TestVersionsFollowTheFile(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("a/doc.txt", "one", api.Public)
	e.put("a/doc.txt", "two", api.Public)
	id := e.versions("a/doc.txt")[0].ID

	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "a/doc.txt", To: "b/doc.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "b/", To: "c/", Recursive: true}); err != nil {
		t.Fatal(err)
	}
	if vs := e.versions("c/doc.txt"); len(vs) != 1 || vs[0].Path != "c/doc.txt" {
		t.Fatalf("after moves: %+v", vs)
	}
	del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "c/doc.txt"})
	if err != nil {
		t.Fatal(err)
	}
	// In the trash the history is as unreachable as the file, but kept.
	_, err = e.svc.StatVersion(e.ctx, e.admin, id)
	wantErr(t, err, service.ErrNotFound)
	e.sweep()
	if _, err := e.svc.Restore(e.ctx, e.admin, del.TrashIDs[0], api.RestoreRequest{Path: "d.txt"}); err != nil {
		t.Fatal(err)
	}
	if got := e.versionContent(id); got != "one" {
		t.Errorf("version after the trash = %q", got)
	}
}

func TestPurgingAFileRemovesItsVersions(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"delete", "trash entry", "trash", "janitor"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			for _, s := range []string{"one", "two", "three"} {
				e.put("doc.txt", s, api.Public)
			}
			e.put("other.txt", "x", api.Public)
			e.put("other.txt", "y", api.Public)
			del, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "doc.txt", Purge: how == "delete"})
			if err != nil {
				t.Fatal(err)
			}
			switch how {
			case "trash entry":
				err = e.svc.PurgeTrashEntry(e.ctx, e.admin, del.TrashIDs[0])
			case "trash":
				_, err = e.svc.PurgeTrash(e.ctx, e.admin, nil)
			case "janitor":
				// Keep the versions out of their own retention.
				svc := e.sibling(func(o *service.Options) { o.VersionRetention = 365 * api.Day })
				e.clock.Advance(15 * api.Day)
				_, err = svc.RunJanitor(e.ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			e.collectAfterGrace()
			if n := e.countFiles("blobs"); n != 2 {
				t.Errorf("blobs = %d, want the two of other.txt", n)
			}
			refs, err := e.storage.DB.BlobRefs(e.ctx)
			if err != nil || len(refs) != 2 {
				t.Errorf("references = %+v, %v", refs, err)
			}
		})
	}
}

func TestVersionRetention(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "one", api.Public)
	e.clock.Advance(100 * api.Day) // age counts from the replacement
	e.put("doc.txt", "two", api.Public)
	e.clock.Advance(13 * api.Day)
	e.put("doc.txt", "three", api.Public)
	if _, err := e.svc.RunJanitor(e.ctx); err != nil {
		t.Fatal(err)
	}
	if vs := e.versions("doc.txt"); len(vs) != 2 {
		t.Fatalf("versions before the retention ends = %+v", vs)
	}
	e.clock.Advance(api.Day + time.Second)
	if _, err := e.svc.RunJanitor(e.ctx); err != nil {
		t.Fatal(err)
	}
	if vs := e.versions("doc.txt"); len(vs) != 1 || vs[0].SHA256 != sha("two") {
		t.Fatalf("versions after the retention = %+v", vs)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 2 {
		t.Errorf("blobs = %d", n)
	}
}

func TestVersionScopesAndPrefixes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, p := range []string{"docs/a.txt", "other/b.txt"} {
		e.put(p, "one", api.Public)
		e.put(p, "two", api.Public)
	}
	inside, outside := e.versions("docs/a.txt")[0].ID, e.versions("other/b.txt")[0].ID
	ro, rw, admin := e.principal(api.ScopeRO, "docs/"), e.principal(api.ScopeRW, "docs/"), e.principal(api.ScopeAdmin, "docs/")

	ops := map[string]func(service.Principal, string, string) error{
		"list": func(p service.Principal, path, _ string) error {
			_, err := e.svc.ListVersions(e.ctx, p, service.VersionParams{Path: path})
			return err
		},
		"stat": func(p service.Principal, _, id string) error { _, err := e.svc.StatVersion(e.ctx, p, id); return err },
		"download": func(p service.Principal, _, id string) error {
			_, err := e.svc.DownloadVersion(e.ctx, p, id)
			return err
		},
		"restore": func(p service.Principal, _, id string) error {
			_, err := e.svc.RestoreVersion(e.ctx, p, id, 99)
			return err
		},
		"purge": func(p service.Principal, _, id string) error { return e.svc.PurgeVersion(e.ctx, p, id) },
		"purge all": func(p service.Principal, path, _ string) error {
			_, err := e.svc.PurgeVersions(e.ctx, p, path)
			return err
		},
	}
	for name, op := range ops {
		wantErr(t, op(ro, "docs/a.txt", inside), service.ErrForbidden)
		byPath := name == "list" || name == "purge all"
		want := service.ErrNotFound // an ID outside the prefix does not exist
		if byPath {
			want = service.ErrForbidden
		}
		wantErr(t, op(admin, "other/b.txt", outside), want)
		if strings.HasPrefix(name, "purge") {
			wantErr(t, op(rw, "docs/a.txt", inside), service.ErrForbidden)
			continue
		}
		err := op(rw, "docs/a.txt", inside)
		if name == "restore" {
			wantErr(t, err, service.ErrPreconditionFailed) // allowed, wrong revision
		} else if err != nil {
			t.Errorf("%s with rw: %v", name, err)
		}
	}
	// The prefix applies to where the file is now.
	if _, err := e.svc.Move(e.ctx, e.admin, api.MoveRequest{From: "docs/a.txt", To: "other/a.txt"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.DownloadVersion(e.ctx, rw, inside)
	wantErr(t, err, service.ErrNotFound)

	if err := e.svc.PurgeVersion(e.ctx, e.admin, inside); err != nil {
		t.Fatal(err)
	}
	wantErr(t, e.svc.PurgeVersion(e.ctx, e.admin, inside), service.ErrNotFound)
	if res, err := e.svc.PurgeVersions(e.ctx, e.admin, "other/b.txt"); err != nil || res.Purged != 1 {
		t.Errorf("purge all = %+v, %v", res, err)
	}
	e.collectAfterGrace()
	if n := e.countFiles("blobs"); n != 2 {
		t.Errorf("blobs = %d", n)
	}
}

func TestSymlinksHaveNoVersions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "one", api.Public)
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "doc.txt", Path: "ln"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: "ln"})
	wantErr(t, err, service.ErrIsSymlink)
	_, err = e.svc.PurgeVersions(e.ctx, e.admin, "ln")
	wantErr(t, err, service.ErrIsSymlink)
	// Purging the symlink leaves the history of its target alone.
	e.put("doc.txt", "two", api.Public)
	if _, err := e.svc.Delete(e.ctx, e.admin, service.DeleteParams{Path: "ln", Purge: true}); err != nil {
		t.Fatal(err)
	}
	if vs := e.versions("doc.txt"); len(vs) != 1 {
		t.Errorf("versions = %+v", vs)
	}
}

// TestCollectorKeepsVersionBlobs: a stray queue entry must not destroy a
// version, just as it must not destroy current content.
func TestCollectorKeepsVersionBlobs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.put("doc.txt", "one", api.Public)
	c, err := e.svc.Download(e.ctx, e.admin, "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	e.put("doc.txt", "two", api.Public)
	err = e.storage.DB.Update(e.ctx, func(tx *store.Tx) error {
		_, err := tx.EnqueueBlobDeletion(e.ctx, c.Object.BlobID, e.clock.Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := e.collectAfterGrace(); n != 0 {
		t.Fatalf("collector deleted %d version blob(s)", n)
	}
	if got := e.versionContent(e.versions("doc.txt")[0].ID); got != "one" {
		t.Errorf("version = %q", got)
	}
}
