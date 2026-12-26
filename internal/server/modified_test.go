package server_test

import (
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

func TestModifiedAtAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	o := h.upload("a.txt", "x", api.HeaderModifiedAt, "2001-02-03T04:05:06.789Z", api.HeaderVisibility, "public")
	if api.FormatModifiedAt(o.ModifiedAt) != "2001-02-03T04:05:06.789Z" {
		t.Fatalf("uploaded = %+v", o)
	}
	if r := h.admin("GET", api.ObjectRoute("a.txt"), ""); !strings.Contains(string(r.body), `"modified_at":"2001-02-03T04:05:06.789Z"`) {
		t.Errorf("stat = %s", r.body)
	}
	r := h.do("PUT", api.ContentRoute("b.txt"), h.ts.AdminKey, strings.NewReader("x"), api.HeaderModifiedAt, "yesterday")
	if r.status != 400 || r.errCode(t) != api.CodeInvalidRequest {
		t.Errorf("bad header = %d %s", r.status, r.body)
	}
	r = h.admin("POST", api.RouteObject, `{"path":"c.txt","content":"x","modified_at":"2001-02-03T04:05:06.5Z"}`)
	expectStatus(t, r, 201)
	if !strings.Contains(string(r.body), `"modified_at":"2001-02-03T04:05:06.5Z"`) {
		t.Errorf("created = %s", r.body)
	}
	r = h.admin("PATCH", api.ObjectRoute("a.txt"), `{"modified_at":"1999-01-01T00:00:00Z"}`)
	expectStatus(t, r, 200)

	// Client time never reaches the public side: no validator and no date in
	// the index depends on it.
	pub := h.do("GET", "/a.txt", "", nil)
	if pub.header.Get("Last-Modified") != "" {
		t.Errorf("public headers = %v", pub.header)
	}
	if idx := h.do("GET", "/?format=json", "", nil); strings.Contains(string(idx.body), "1999") || strings.Contains(string(idx.body), "modified_at") {
		t.Errorf("index = %s", idx.body)
	}
}
