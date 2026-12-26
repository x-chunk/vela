package server_test

import (
	"testing"

	"go.xchunk.org/vela/api"
)

func TestMoveReplaceAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := h.upload("a.txt", "old", api.HeaderTags, "keep")
	h.upload("tmp", "new")

	for body, want := range map[string]struct {
		status int
		code   api.ErrorCode
	}{
		`{"from":"tmp","to":"a.txt","replace":true,"overwrite":true}`:     {400, api.CodeInvalidRequest},
		`{"from":"tmp/","to":"a/","replace":true,"recursive":true}`:       {400, api.CodeInvalidRequest},
		`{"from":"tmp","to":"a.txt","replace":true,"to_revision":5}`:      {412, api.CodePreconditionFailed},
		`{"from":"tmp","to":"a.txt","replace":true,"from_revision":5}`:    {412, api.CodePreconditionFailed},
		`{"from":"missing","to":"a.txt","replace":true}`:                  {404, api.CodeNotFound},
		`{"from":"tmp","to":"a.txt"}`:                                     {409, api.CodeAlreadyExists},
		`{"from":"tmp","to":"a.txt","replace":true,"from_revision":"r1"}`: {400, api.CodeInvalidRequest},
	} {
		if r := h.admin("POST", api.RouteMove, body); r.status != want.status || r.errCode(t) != want.code {
			t.Errorf("%s: %d %s; want %d %s", body, r.status, r.body, want.status, want.code)
		}
	}
	r := h.admin("POST", api.RouteMove, `{"from":"tmp","to":"a.txt","replace":true,"from_revision":1,"to_revision":1}`)
	expectStatus(t, r, 200)
	var out api.MoveResponse
	r.json(t, &out)
	if !out.Replaced || out.Moved != 1 || out.Object == nil || out.Object.ID != a.ID || out.Object.Revision != 2 || len(out.Object.Tags) != 1 {
		t.Errorf("replace = %s", r.body)
	}
	// Requests of older clients get exactly the response they always got.
	r = h.admin("POST", api.RouteMove, `{"from":"a.txt","to":"b.txt","overwrite":false,"recursive":false}`)
	if string(r.body) != "{\"moved\":1,\"policies_moved\":0}\n" {
		t.Errorf("plain move = %s", r.body)
	}
}
