package service_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/domain"
	"go.xchunk.org/vela/internal/service"
)

func edits(pairs ...string) api.TextEditRequest {
	var r api.TextEditRequest
	for i := 0; i+1 < len(pairs); i += 2 {
		r.Edits = append(r.Edits, api.TextEdit{OldText: pairs[i], NewText: pairs[i+1]})
	}
	return r
}

func TestEditTextKeepsIdentityAndMetadata(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	vis := api.Public
	orig, _, err := e.svc.Upload(e.ctx, e.admin, service.UploadInput{
		Path: "notes/todo.md", Body: strings.NewReader("# Todo\n- [ ] deploy\n"), ContentLength: -1,
		ContentType: "text/markdown; charset=utf-8", Title: ptr("Todo"), Tags: &[]string{"work"}, Visibility: &vis,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Second)
	res, err := e.svc.EditText(e.ctx, e.principal(api.ScopeRW, "notes/"), "notes/todo.md", edits("- [ ] deploy", "- [x] deploy"), orig.Revision)
	if err != nil {
		t.Fatal(err)
	}
	o := res.Object
	if !res.Changed || o.ID != orig.ID || o.Revision != orig.Revision+1 || o.Title != "Todo" ||
		!reflect.DeepEqual(o.Tags, []string{"work"}) || o.Visibility != api.Public ||
		o.ContentType != "text/markdown; charset=utf-8" || o.SHA256 != sha("# Todo\n- [x] deploy\n") ||
		o.Size != int64(len("# Todo\n- [x] deploy\n")) || !o.UpdatedAt.After(orig.UpdatedAt) {
		t.Fatalf("edited object = %+v", res)
	}
	if want := []api.TextEditResult{{Replacements: 1, StartLine: 2, EndLine: 2}}; !reflect.DeepEqual(res.Edits, want) {
		t.Errorf("edits = %+v; want %+v", res.Edits, want)
	}
	c, err := e.svc.Download(e.ctx, e.admin, "notes/todo.md")
	if err != nil || e.read(c) != "# Todo\n- [x] deploy\n" {
		t.Fatalf("content after edit = %q, %v", e.read(c), err)
	}
	// The replaced content becomes a version, like any overwritten content.
	if l, err := e.svc.ListVersions(e.ctx, e.admin, service.VersionParams{Path: o.Path}); err != nil || len(l.Versions) != 1 || l.Versions[0].SHA256 != orig.SHA256 {
		t.Errorf("versions after the edit = %+v, %v", l, err)
	}
	if n := e.collectAfterGrace(); n != 0 {
		t.Errorf("collected %d blobs of a kept version", n)
	}
}

func TestEditTextNoChange(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	orig := e.put("a.txt", "x y\n", api.Private)
	blobs := e.countFiles("blobs")
	res, err := e.svc.EditText(e.ctx, e.admin, "a.txt", edits("x", "z", "z", "x"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed || res.Object.Revision != orig.Revision || len(res.Edits) != 2 {
		t.Fatalf("result = %+v; want unchanged revision %d", res, orig.Revision)
	}
	if n := e.countFiles("blobs"); n != blobs {
		t.Errorf("blobs = %d; want %d (nothing written)", n, blobs)
	}
}

func TestEditTextRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	file := e.put("docs/a.txt", "alpha\nbeta\nbeta\n", api.Private)
	e.put("docs/bin", "a\x00b", api.Private)
	e.put("docs/big.txt", strings.Repeat("x", 1<<10+1), api.Private)
	e.put("docs/full.txt", strings.Repeat("y", 1<<10), api.Private)
	if _, _, err := e.svc.CreateSymlink(e.ctx, e.admin, api.CreateSymlinkRequest{Source: "docs/a.txt", Path: "docs/link"}); err != nil {
		t.Fatal(err)
	}
	blobs := e.countFiles("blobs")
	tests := []struct {
		name  string
		p     service.Principal
		path  string
		req   api.TextEditRequest
		rev   int64
		kind  error
		check func(*service.Error) bool
	}{
		{"read-only key", e.principal(api.ScopeRO, ""), "docs/a.txt", edits("alpha", "A"), 0, service.ErrForbidden, nil},
		{"outside prefix", e.principal(api.ScopeRW, "other/"), "docs/a.txt", edits("alpha", "A"), 0, service.ErrForbidden, nil},
		{"invalid request", e.admin, "docs/a.txt", api.TextEditRequest{}, 0, service.ErrInvalidRequest, nil},
		{"missing", e.admin, "docs/none.txt", edits("a", "b"), 0, service.ErrNotFound, nil},
		{"symlink", e.admin, "docs/link", edits("alpha", "A"), 0, service.ErrIsSymlink, nil},
		{"stale revision", e.admin, "docs/a.txt", edits("alpha", "A"), file.Revision + 1, service.ErrPreconditionFailed,
			func(se *service.Error) bool { return se.Details["current_revision"] == file.Revision }},
		{"binary", e.admin, "docs/bin", edits("a", "b"), 0, service.ErrNotText, nil},
		{"file too large", e.admin, "docs/big.txt", edits("x", "y"), 0, service.ErrTooLarge,
			func(se *service.Error) bool { return se.Details["limit_bytes"] == int64(1<<10) }},
		{"result too large", e.admin, "docs/full.txt", api.TextEditRequest{Edits: []api.TextEdit{{OldText: "y", NewText: "yy", ReplaceAll: true}}}, 0, service.ErrTooLarge, nil},
		{"not found", e.admin, "docs/a.txt", edits("alpha", "A", "gamma", "G"), 0, service.ErrEditNotFound,
			func(se *service.Error) bool { return se.Details["edit_index"] == 1 }},
		{"ambiguous", e.admin, "docs/a.txt", edits("beta", "B"), 0, service.ErrEditAmbiguous,
			func(se *service.Error) bool { return reflect.DeepEqual(se.Details["lines"], []int{2, 3}) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := e.svc.EditText(e.ctx, tt.p, tt.path, tt.req, tt.rev)
			wantErr(t, err, tt.kind)
			var se *service.Error
			if tt.check != nil && (!errors.As(err, &se) || !tt.check(se)) {
				t.Errorf("details of %v = %+v", err, se)
			}
		})
	}
	if c, err := e.svc.Download(e.ctx, e.admin, "docs/a.txt"); err != nil || e.read(c) != "alpha\nbeta\nbeta\n" {
		t.Fatalf("a failed edit changed the file: %q, %v", e.read(c), err)
	}
	if n := e.countFiles("blobs"); n != blobs {
		t.Errorf("blobs = %d; want %d: a refused edit left content behind", n, blobs)
	}
}

// racingStore lets another writer change the file right after EditText has
// read its metadata, before the edit is stored.
type racingStore struct {
	service.Store
	race func()
}

func (s *racingStore) ObjectByPath(ctx context.Context, path string) (domain.Object, error) {
	o, err := s.Store.ObjectByPath(ctx, path)
	if s.race != nil {
		s.race()
	}
	return o, err
}

func TestEditTextConcurrentChange(t *testing.T) {
	t.Parallel()
	t.Run("retried without If-Match", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.put("a.txt", "one\ntwo\n", api.Private)
		other := e.sibling(nil)
		var raced atomic.Bool
		service.DecorateStore(e.svc, func(real service.Store) service.Store {
			return &racingStore{Store: real, race: func() {
				if raced.CompareAndSwap(false, true) {
					if _, _, err := other.Upload(e.ctx, e.admin, service.UploadInput{Path: "a.txt", Body: strings.NewReader("one\ntwo\nthree\n"), ContentLength: -1}); err != nil {
						t.Error(err)
					}
				}
			}}
		})
		blobs := e.countFiles("blobs")
		res, err := e.svc.EditText(e.ctx, e.admin, "a.txt", edits("two", "2"), 0)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := e.svc.Download(e.ctx, e.admin, "a.txt")
		if got := e.read(c); got != "one\n2\nthree\n" || res.Object.Revision != 3 {
			t.Fatalf("content = %q, revision %d; want the edit applied to the concurrent version", got, res.Object.Revision)
		}
		// The concurrent upload and the retried edit each add one blob; the
		// discarded attempt leaves none behind.
		if n := e.countFiles("blobs"); n != blobs+2 {
			t.Errorf("blobs = %d; want %d", n, blobs+2)
		}
	})
	t.Run("refused with If-Match", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		orig := e.put("a.txt", "one\ntwo\n", api.Private)
		other := e.sibling(nil)
		var raced atomic.Bool
		service.DecorateStore(e.svc, func(real service.Store) service.Store {
			return &racingStore{Store: real, race: func() {
				if raced.CompareAndSwap(false, true) {
					if _, _, err := other.Upload(e.ctx, e.admin, service.UploadInput{Path: "a.txt", Body: strings.NewReader("one\ntwo\n!\n"), ContentLength: -1}); err != nil {
						t.Error(err)
					}
				}
			}}
		})
		_, err := e.svc.EditText(e.ctx, e.admin, "a.txt", edits("two", "2"), orig.Revision)
		wantErr(t, err, service.ErrPreconditionFailed)
	})
	t.Run("gives up when the file keeps changing", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.put("a.txt", "one\ntwo\n", api.Private)
		other := e.sibling(nil)
		var n atomic.Int32
		service.DecorateStore(e.svc, func(real service.Store) service.Store {
			return &racingStore{Store: real, race: func() {
				body := "one\ntwo\n" + strings.Repeat("!", int(n.Add(1)))
				if _, _, err := other.Upload(e.ctx, e.admin, service.UploadInput{Path: "a.txt", Body: strings.NewReader(body), ContentLength: -1}); err != nil {
					t.Error(err)
				}
			}}
		})
		_, err := e.svc.EditText(e.ctx, e.admin, "a.txt", edits("two", "2"), 0)
		wantErr(t, err, service.ErrConflict)
	})
}

func TestInfoAnnouncesTextEdits(t *testing.T) {
	t.Parallel()
	if e := newEnv(t); !e.svc.Info(e.admin).Features.TextEdits {
		t.Fatal("features.text_edits = false")
	}
}
