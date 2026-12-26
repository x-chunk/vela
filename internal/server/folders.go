package server

import (
	"net/http"

	"go.xchunk.org/vela/internal/service"
)

// Empty directories (docs/SPEC-folders.md). Not to be confused with
// /api/v1/dirs, which holds the index policies of directories.

func (s *Server) handleFolderStat(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	f, err := s.svc.StatFolder(r.Context(), p, r.PathValue("path"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, f)
	return nil
}

func (s *Server) handleFolderCreate(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	f, created, err := s.svc.CreateFolder(r.Context(), p, r.PathValue("path"))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, f)
	return nil
}

func (s *Server) handleFolderRemove(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	if err := s.svc.RemoveFolder(r.Context(), p, r.PathValue("path")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
