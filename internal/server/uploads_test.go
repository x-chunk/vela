package server_test

import (
	"fmt"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
	"go.xchunk.org/vela/internal/testutil"
)

func TestUploadsAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t, testutil.WithServiceOptions(func(o *service.Options) { o.UploadPartSize = 4 }))
	r := h.admin("POST", api.RouteUploads, `{"path":"a.txt","size":6,"tags":["x"],"visibility":"public"}`)
	expectStatus(t, r, 201)
	var s api.UploadSession
	r.json(t, &s)
	at := api.RouteUploads + "/" + s.ID
	if r.header.Get("Location") != at || s.PartSize != 4 || s.Completed || strings.Contains(string(r.body), `"object"`) {
		t.Fatalf("created = %s", r.body)
	}
	expectStatus(t, h.admin("PUT", at+"/parts/1", "abcd"), 200)
	for _, tc := range []struct {
		method, path, body string
		status             int
		code               api.ErrorCode
	}{
		{"PUT", at + "/parts/3", "x", 400, api.CodeInvalidRequest},
		{"PUT", at + "/parts/x", "x", 400, api.CodeInvalidRequest},
		{"PUT", at + "/parts/2", "x", 400, api.CodeInvalidRequest},
		{"POST", at + "/complete", `{"sha256":"` + strings.Repeat("0", 64) + `"}`, 409, api.CodeConflict},
		{"POST", api.RouteUploads, `{"path":"a.txt","size":6,"bogus":1}`, 400, api.CodeInvalidRequest},
		{"POST", api.RouteUploads, `{"path":"a.txt","size":999999999}`, 413, api.CodePayloadTooLarge},
		{"GET", api.RouteUploads + "/01jb6z00000000000000000000", "", 404, api.CodeNotFound},
		{"POST", at, "", 405, api.CodeMethodNotAllowed},
	} {
		if r := h.admin(tc.method, tc.path, tc.body); r.status != tc.status || r.errCode(t) != tc.code {
			t.Errorf("%s %s = %d %s; want %d %s", tc.method, tc.path, r.status, r.body, tc.status, tc.code)
		}
	}
	r = h.do("PUT", at+"/parts/2", h.ts.AdminKey, strings.NewReader("ef"), api.HeaderSHA256, strings.Repeat("0", 64))
	if r.status != 400 || r.errCode(t) != api.CodeChecksumMismatch {
		t.Errorf("corrupted part = %d %s", r.status, r.body)
	}
	expectStatus(t, h.admin("PUT", at+"/parts/2", "ef"), 200)
	r = h.admin("GET", api.RouteUploads+"?path=a.txt", "")
	var l api.UploadList
	r.json(t, &l)
	if len(l.Uploads) != 1 || l.Uploads[0].ReceivedBytes != 6 {
		t.Errorf("list = %s", r.body)
	}
	const digest = "bef57ec7f53a6d40beb640a780a639c83bc29ac8a9816f1fc6c5c6dcd93c4721" // of "abcdef"
	for range 2 {
		r = h.admin("POST", at+"/complete", `{"sha256":"`+digest+`"}`)
		expectStatus(t, r, 201)
		if r.header.Get("ETag") != `"r1"` || r.header.Get("Location") != api.ObjectRoute("a.txt") {
			t.Errorf("headers = %v", r.header)
		}
	}
	if got := h.do("GET", "/a.txt", "", nil); string(got.body) != "abcdef" {
		t.Errorf("content = %q", got.body)
	}
	expectStatus(t, h.admin("DELETE", at, ""), 204)
	expectStatus(t, h.admin("DELETE", at, ""), 404)
	for _, m := range []string{"GET", "DELETE"} {
		expectStatus(t, h.do(m, at, "", nil), 401)
	}
}

func TestTooManyUploadsStatus(t *testing.T) {
	t.Parallel()
	h := newHarness(t, testutil.WithServiceOptions(func(o *service.Options) { o.MaxUploadSessions = 1 }))
	for i, want := range []int{201, 429} {
		r := h.admin("POST", api.RouteUploads, fmt.Sprintf(`{"path":"f%d","size":1}`, i))
		expectStatus(t, r, want)
		if want == 429 && r.errCode(t) != api.CodeTooManyUploads {
			t.Errorf("code = %s", r.body)
		}
	}
}
