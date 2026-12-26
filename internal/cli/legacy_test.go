package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.xchunk.org/vela/api"
)

// legacyServer makes the harness talk to a server without the features of
// v0.12.0: unknown routes are 404, /info announces only what v0.11.1 did, and
// unknown JSON fields are errors, as they are in every release.
func legacyServer(t *testing.T, h *harness) {
	t.Helper()
	handler := h.ts.Server.Handler()
	unknownRoutes := []string{"versions", "uploads", "folders"}
	unknownFields := []string{`"replace"`, `"from_revision"`, `"to_revision"`, `"modified_at"`}
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range unknownRoutes {
			if route := api.APIPrefix + "/" + name; r.URL.Path == route || strings.HasPrefix(r.URL.Path, route+"/") {
				r = r.Clone(r.Context())
				r.URL.Path, r.URL.RawPath = api.APIPrefix+"/legacy-unknown", ""
			}
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			for _, field := range unknownFields {
				if bytes.Contains(b, []byte(field)) {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(api.ErrorResponse{Error: &api.Error{Code: api.CodeInvalidRequest, Message: "invalid JSON: json: unknown field " + field}})
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		if r.URL.Path != api.RouteInfo {
			handler.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		var info map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Error(err)
		}
		info["features"] = map[string]bool{"symlinks": true, "symlink_tree_skip": true, "text_edits": true}
		info["server_version"] = "v0.11.1"
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(info)
	}))
	t.Cleanup(legacy.Close)
	h.env["VELA_URL"] = legacy.URL
}

// unsupported checks that a command names the missing feature and the remedy.
func (h *harness) unsupported(what string, args ...string) {
	h.t.Helper()
	r := h.exec("", args...)
	if r.code != exitError || !strings.Contains(r.stderr, "v0.11.1) does not support "+what) || !strings.Contains(r.stderr, "upgrade velad") {
		h.t.Errorf("vela %s against an old server: exit %d, %s", strings.Join(args, " "), r.code, r.stderr)
	}
}
