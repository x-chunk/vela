package server

import (
	"net/http"
	"strconv"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/service"
)

// Resumable uploads (docs/SPEC-uploads.md).

func (s *Server) handleUploadList(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	list, err := s.svc.ListUploads(r.Context(), p, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

func (s *Server) handleUploadCreate(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	var req api.CreateUploadRequest
	if err := decodeJSON(w, r, smallBodyLimit, &req); err != nil {
		return err
	}
	session, err := s.svc.CreateUpload(r.Context(), p, req)
	if err != nil {
		return err
	}
	w.Header().Set("Location", api.RouteUploads+"/"+session.ID)
	writeJSON(w, http.StatusCreated, session)
	return nil
}

func (s *Server) handleUploadStat(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	session, err := s.svc.StatUpload(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, session)
	return nil
}

func (s *Server) handleUploadPart(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil {
		return requestError(service.ErrInvalidRequest, "the part number must be an integer")
	}
	in := service.UploadPartInput{Number: number, Body: r.Body, ContentLength: r.ContentLength}
	if v, ok := headerValue(r.Header, api.HeaderSHA256); ok {
		in.SHA256 = v
	}
	session, err := s.svc.PutUploadPart(r.Context(), p, r.PathValue("id"), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, session)
	return nil
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	var req api.CompleteUploadRequest
	if err := decodeOptionalJSON(w, r, smallBodyLimit, &req); err != nil {
		return err
	}
	o, created, err := s.svc.CompleteUpload(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeUploaded(w, o, created)
	return nil
}

func (s *Server) handleUploadAbort(w http.ResponseWriter, r *http.Request, p service.Principal) error {
	if err := s.svc.AbortUpload(r.Context(), p, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
