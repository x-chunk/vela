package server_test

import (
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
)

func TestFoldersAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t, testutil.WithServiceOptions(func(o *service.Options) { o.DefaultVisibility = api.Public }))
	at := api.FolderRoute("docs/a b/")
	expectStatus(t, h.admin("GET", at, ""), 404)
	r := h.admin("PUT", at, "")
	expectStatus(t, r, 201)
	if string(r.body) != "{\"path\":\"docs/a b/\",\"explicit\":true,\"empty\":true}\n" {
		t.Errorf("created = %s", r.body)
	}
	// With or without the slash, and as often as one likes.
	expectStatus(t, h.admin("PUT", strings.TrimSuffix(at, "/"), ""), 200)
	expectStatus(t, h.admin("GET", at, ""), 200)

	r = h.admin("GET", api.RouteObject+"?prefix=docs/a%20b/", "")
	if string(r.body) != "{\"prefix\":\"docs/a b/\",\"dirs\":[],\"objects\":[],\"next_cursor\":\"\",\"exists\":true}\n" {
		t.Errorf("empty directory = %s", r.body)
	}
	r = h.admin("GET", api.RouteObject+"?recursive=true&include_placeholders=true", "")
	if !strings.Contains(string(r.body), `"placeholder":true`) {
		t.Errorf("with placeholders = %s", r.body)
	}
	for _, path := range []string{api.RouteObject + "?recursive=true", api.RouteTrash} {
		if r := h.admin("GET", path, ""); strings.Contains(string(r.body), "placeholder") || strings.Contains(string(r.body), api.PlaceholderName) {
			t.Errorf("%s = %s", path, r.body)
		}
	}
	for _, path := range []string{"/docs/a%20b/.velakeep", "/docs/a%20b/", "/docs/a%20b", "/docs/"} {
		if r := h.do("GET", path, "", nil); r.status != 404 {
			t.Errorf("anonymous %s = %d", path, r.status)
		}
	}
	if r := h.do("GET", "/?format=json", "", nil); strings.Contains(string(r.body), "docs") {
		t.Errorf("index = %s", r.body)
	}

	expectStatus(t, h.admin("PUT", api.FolderRoute("docs/"), ""), 200)
	r = h.admin("DELETE", api.FolderRoute("docs/"), "")
	if r.status != 409 || r.errCode(t) != api.CodeDirNotEmpty {
		t.Errorf("rmdir of a full directory = %d %s", r.status, r.body)
	}
	expectStatus(t, h.admin("DELETE", at, ""), 204)
	expectStatus(t, h.admin("DELETE", at, ""), 404)
	h.upload("file", "x")
	r = h.admin("PUT", api.FolderRoute("file/"), "")
	if r.status != 409 || r.errCode(t) != api.CodePathConflict {
		t.Errorf("mkdir over a file = %d %s", r.status, r.body)
	}
	expectStatus(t, h.admin("PUT", api.RouteFolders+"/", ""), 400)
	expectStatus(t, h.admin("GET", api.RouteFolders+"/", ""), 200)
	expectStatus(t, h.do("PUT", at, "", nil), 401)
}
