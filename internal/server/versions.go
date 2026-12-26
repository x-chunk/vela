package server

import (
	"net/http"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
)

// Previous versions of files (docs/SPEC-versions.md). They exist only here,
// behind an API key: no public route resolves a version.

func (s *Server) handleVersionList(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	q := r.URL.Query()
	limit, err := intParam(q.Get("limit"), "limit")
	if err != nil {
		return err
	}
	list, err := s.svc.ListVersions(r.Context(), p, service.VersionParams{Path: q.Get("path"), Limit: limit, Cursor: q.Get("cursor")})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

func (s *Server) handleVersionStat(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	v, err := s.svc.StatVersion(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) handleVersionDownload(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	c, err := s.svc.DownloadVersion(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	s.deliver(w, r, c, privatePolicy)
	return nil
}

func (s *Server) handleVersionRestore(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	ifMatch, err := ifMatchHeader(r)
	if err != nil {
		return err
	}
	o, err := s.svc.RestoreVersion(r.Context(), p, r.PathValue("id"), ifMatch)
	if err != nil {
		return err
	}
	w.Header().Set("ETag", api.FormatRevisionETag(o.Revision))
	writeJSON(w, http.StatusOK, o)
	return nil
}

func (s *Server) handleVersionPurge(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	if err := s.svc.PurgeVersion(r.Context(), p, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleVersionPurgeAll(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	res, err := s.svc.PurgeVersions(r.Context(), p, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}
