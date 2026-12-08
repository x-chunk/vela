package server_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
)

func TestEditText(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := h.upload("notes/todo.md", "# Todo\n- [ ] deploy\n- [ ] test\n", "Content-Type", "text/markdown")

	r := h.admin("PATCH", api.ContentRoute("notes/todo.md"),
		`{"edits":[{"old_text":"- [ ] deploy","new_text":"- [x] deploy"}]}`, "If-Match", api.FormatRevisionETag(o.Revision))
	expectStatus(t, r, http.StatusOK)
	var res api.TextEditResponse
	r.json(t, &res)
	if !res.Changed || res.Object.ID != o.ID || res.Object.Revision != o.Revision+1 || res.Object.ContentType != o.ContentType ||
		!reflect.DeepEqual(res.Edits, []api.TextEditResult{{Replacements: 1, StartLine: 2, EndLine: 2}}) {
		t.Fatalf("edit response = %+v", res)
	}
	if r.header.Get("ETag") != api.FormatRevisionETag(res.Object.Revision) {
		t.Errorf("ETag = %q", r.header.Get("ETag"))
	}
	got := h.admin("GET", api.ContentRoute("notes/todo.md"), "")
	if string(got.body) != "# Todo\n- [x] deploy\n- [ ] test\n" {
		t.Fatalf("content = %q", got.body)
	}

	r = h.admin("PATCH", api.ContentRoute("notes/todo.md"), `{"edits":[{"old_text":"test","new_text":"check"},{"old_text":"zzz","new_text":"y"}]}`)
	expectStatus(t, r, http.StatusUnprocessableEntity)
	var e api.ErrorResponse
	r.json(t, &e)
	if e.Error.Code != api.CodeEditNotFound || e.Error.Details["edit_index"] != float64(1) {
		t.Fatalf("not found error = %+v", e.Error)
	}
	r = h.admin("PATCH", api.ContentRoute("notes/todo.md"), `{"edits":[{"old_text":"[","new_text":"("}]}`)
	expectStatus(t, r, http.StatusUnprocessableEntity)
	r.json(t, &e)
	if e.Error.Code != api.CodeEditAmbiguous || e.Error.Details["edit_index"] != float64(0) ||
		!reflect.DeepEqual(e.Error.Details["lines"], []any{float64(2), float64(3)}) {
		t.Fatalf("ambiguous error = %+v", e.Error)
	}
	r = h.admin("PATCH", api.ContentRoute("notes/todo.md"), `{"edits":[{"old_text":"x","new_text":"y"}]}`, "If-Match", `"r1"`)
	expectStatus(t, r, http.StatusPreconditionFailed)
	expectStatus(t, h.admin("PATCH", api.ContentRoute("notes/todo.md"), `{"edits":[]}`), http.StatusBadRequest)
	expectStatus(t, h.admin("PATCH", api.ContentRoute("notes/todo.md"), `{"edits":[{"old_text":"a"}],"bogus":1}`), http.StatusBadRequest)

	h.upload("bin", "a\x00b")
	r = h.admin("PATCH", api.ContentRoute("bin"), `{"edits":[{"old_text":"a","new_text":"b"}]}`)
	expectStatus(t, r, http.StatusUnprocessableEntity)
	if r.errCode(t) != api.CodeNotText {
		t.Fatal(string(r.body))
	}

	r = h.admin("DELETE", api.ContentRoute("notes/todo.md"), "")
	expectStatus(t, r, http.StatusMethodNotAllowed)
	if r.header.Get("Allow") != "GET, HEAD, PATCH, PUT" {
		t.Errorf("Allow = %q", r.header.Get("Allow"))
	}
}

func TestEditTextBodyLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, testutil.WithServiceOptions(func(o *service.Options) { o.MaxCreate = 1 << 10 }))
	h.upload("a.txt", "a")
	// Escaped like Go's encoder escapes "<": six bytes per byte, for an
	// old_text and a new_text of the full limit, still fits.
	full := strings.Repeat(`<`, 1<<10)
	r := h.admin("PATCH", api.ContentRoute("a.txt"), `{"edits":[{"old_text":"`+full+`","new_text":"`+full+`x"}]}`)
	expectStatus(t, r, http.StatusUnprocessableEntity)
	r = h.admin("PATCH", api.ContentRoute("a.txt"), `{"edits":[{"old_text":"a","new_text":"`+strings.Repeat("x", 80<<10)+`"}]}`)
	expectStatus(t, r, http.StatusRequestEntityTooLarge)
}
