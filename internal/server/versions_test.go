package server_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/testutil"
)

func (h *harness) versionList(path string) api.VersionList {
	h.t.Helper()
	r := h.admin("GET", api.RouteVersions+"?path="+url.QueryEscape(path), "")
	expectStatus(h.t, r, 200)
	var l api.VersionList
	r.json(h.t, &l)
	return l
}

func TestVersionsAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.upload("docs/a b.txt", "one", api.HeaderVisibility, "public")
	h.upload("docs/a b.txt", "two")
	l := h.versionList("docs/a b.txt")
	if l.Path != "docs/a b.txt" || len(l.Versions) != 1 || l.Versions[0].Size != 3 || l.NextCursor != "" {
		t.Fatalf("list = %+v", l)
	}
	at := api.RouteVersions + "/" + l.Versions[0].ID

	r := h.admin("GET", at, "")
	expectStatus(t, r, 200)
	var v api.Version
	r.json(t, &v)
	if v != l.Versions[0] {
		t.Errorf("stat = %+v", v)
	}
	r = h.admin("GET", at+"/content", "")
	expectStatus(t, r, 200)
	if string(r.body) != "one" || r.header.Get("ETag") != `"sha256:`+v.SHA256+`"` || r.header.Get("Cache-Control") != "private, no-store" ||
		!strings.Contains(r.header.Get("Content-Disposition"), "a%20b.txt") {
		t.Errorf("download = %q %v", r.body, r.header)
	}
	expectStatus(t, h.admin("GET", at+"/content", "", "Range", "bytes=1-1"), http.StatusPartialContent)

	r = h.admin("POST", at+"/restore", "", "If-Match", `"r9"`)
	if r.status != 412 || r.errCode(t) != api.CodePreconditionFailed {
		t.Errorf("stale restore = %d %s", r.status, r.body)
	}
	r = h.admin("POST", at+"/restore", "", "If-Match", `"r2"`)
	expectStatus(t, r, 200)
	var o api.Object
	r.json(t, &o)
	if o.SHA256 != v.SHA256 || o.Revision != 3 || r.header.Get("ETag") != `"r3"` {
		t.Errorf("restore = %+v", o)
	}
	if got := h.do("GET", "/docs/a%20b.txt", "", nil); string(got.body) != "one" {
		t.Errorf("public content after the restore = %q", got.body)
	}

	h.upload("docs/a b.txt", "three")
	l = h.versionList("docs/a b.txt")
	if len(l.Versions) != 2 {
		t.Fatalf("versions = %+v", l)
	}
	expectStatus(t, h.admin("DELETE", api.RouteVersions+"/"+l.Versions[0].ID, ""), 204)
	expectStatus(t, h.admin("DELETE", api.RouteVersions+"/"+l.Versions[0].ID, ""), 404)
	r = h.admin("DELETE", api.RouteVersions+"?path=docs/a+b.txt", "")
	expectStatus(t, r, 200)
	if string(r.body) != "{\"purged\":1}\n" {
		t.Errorf("purge all = %s", r.body)
	}
	// Without a path there is nothing to purge, least of all everything.
	expectStatus(t, h.admin("DELETE", api.RouteVersions, ""), 400)
	expectStatus(t, h.admin("GET", api.RouteVersions, ""), 400)
	expectStatus(t, h.admin("PUT", at, "x"), 405)
	expectStatus(t, h.do("GET", at+"/content", "", nil), 401)
}

// TestVersionsStayPrivate: neither the public side nor a signed link nor the
// index of a public file gives access to its previous content.
func TestVersionsStayPrivate(t *testing.T) {
	t.Parallel()
	h := newWebHarness(t)
	h.upload("a.txt", "secret draft", api.HeaderVisibility, "public")
	h.upload("a.txt", "final")
	id := h.versionList("a.txt").Versions[0].ID
	session := h.session(h.ts.AdminKey)
	for _, path := range []string{"/" + id, "/versions/" + id, "/a.txt/" + id, "/s/" + id, "/s/" + id + "/a.txt?exp=9999999999&sig=x", "/_vela/versions/" + id} {
		if r := h.do("GET", path, "", nil); r.status != 404 {
			t.Errorf("anonymous %s = %d", path, r.status)
		}
		if r := h.as(session, "GET", path); r.status != 404 {
			t.Errorf("session %s = %d", path, r.status)
		}
	}
	// A session is not an API key.
	if r := h.as(session, "GET", api.RouteVersions+"/"+id+"/content"); r.status != 401 {
		t.Errorf("session on the API = %d", r.status)
	}
	for _, r := range []resp{h.do("GET", "/?format=json", "", nil), h.as(session, "GET", "/?format=json"), h.as(session, "GET", "/")} {
		if strings.Contains(string(r.body), id) || strings.Contains(string(r.body), `"count":2`) {
			t.Errorf("index mentions the version: %s", r.body)
		}
	}
}

func TestVersionDownloadThroughAccel(t *testing.T) {
	t.Parallel()
	h := newHarness(t, testutil.WithAccel("/_blobs/"))
	h.upload("a.txt", "one")
	h.upload("a.txt", "two")
	id := h.versionList("a.txt").Versions[0].ID
	r := h.admin("GET", api.RouteVersions+"/"+id+"/content", "")
	expectStatus(t, r, 200)
	cur := h.admin("GET", api.RouteCont+"/a.txt", "")
	if loc := r.header.Get("X-Accel-Redirect"); !strings.HasPrefix(loc, "/_blobs/") || loc == cur.header.Get("X-Accel-Redirect") {
		t.Errorf("accel location = %q", loc)
	}
}
