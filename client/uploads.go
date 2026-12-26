package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"go.xchunk.org/vela/api"
)

// Resumable uploads (docs/SPEC-uploads.md). StartUpload opens a session on
// the server; its ID is all a caller has to remember to finish the upload
// later, even from another process:
//
//	s, err := c.StartUpload(ctx, "videos/talk.mp4", client.UploadOptions{Size: size})
//	// store s.ID, then, as often as it takes:
//	obj, created, err := c.ResumeUpload(ctx, s.ID, file, client.ResumeOptions{})
//
// ResumeUpload continues from what the server has and may be called again
// after any failure for which Resumable reports true. Servers announce the
// feature with features.resumable_uploads.

// ErrSourceChanged is returned by ResumeUpload when the source does not hold
// the content the session was opened for.
var ErrSourceChanged = errors.New("the source changed since the upload was started")

func uploadRoute(id string) string { return api.RouteUploads + "/" + url.PathEscape(id) }

// StartUpload opens a resumable upload of opts.Size bytes to path. The other
// options mean what they do for Upload; SHA256 may also be left to
// ResumeUpload. The object changes only when the upload completes.
//
// The request is retried like an idempotent one. If a response is lost, the
// session it announced stays unused until it expires.
func (c *Client) StartUpload(ctx context.Context, path string, opts UploadOptions) (*api.UploadSession, error) {
	req := api.CreateUploadRequest{
		Path:        strings.TrimLeft(path, "/"),
		Size:        opts.Size,
		SHA256:      opts.SHA256,
		ClientRef:   opts.ClientRef,
		ContentType: opts.ContentType,
		Title:       opts.Title,
		Description: opts.Description,
		ExpiresAt:   opts.ExpiresAt,
		ClearExpiry: opts.ClearExpiry,
		ModifiedAt:  opts.ModifiedAt,
		CreateOnly:  opts.CreateOnly,
		IfRevision:  opts.IfRevision,
	}
	if opts.ClearExpiry {
		req.ExpiresAt = nil // as in Upload
	}
	if opts.Visibility != "" {
		req.Visibility = &opts.Visibility
	}
	if opts.Disposition != "" {
		req.Disposition = &opts.Disposition
	}
	if opts.Tags != nil {
		req.Tags = &opts.Tags
	}
	b, err := jsonBody(req)
	if err != nil {
		return nil, err
	}
	var s api.UploadSession
	if err := c.call(ctx, request{method: http.MethodPost, route: api.RouteUploads, jsonBody: b, idempotent: true}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// GetUpload returns the state of a session: how much the server has stored,
// and for a completed one the resulting object. An expired or aborted session
// is not_found.
func (c *Client) GetUpload(ctx context.Context, id string) (*api.UploadSession, error) {
	var s api.UploadSession
	if err := c.call(ctx, request{method: http.MethodGet, route: uploadRoute(id), idempotent: true}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// ListUploads lists the unfinished sessions within the key's prefix, oldest
// first, or only those for path if it is not empty.
func (c *Client) ListUploads(ctx context.Context, path string) ([]api.UploadSession, error) {
	q := url.Values{}
	if path != "" {
		q.Set("path", strings.TrimLeft(path, "/"))
	}
	var l api.UploadList
	if err := c.call(ctx, request{method: http.MethodGet, route: api.RouteUploads, query: q, idempotent: true}, &l); err != nil {
		return nil, err
	}
	return l.Uploads, nil
}

// PutUploadPart sends one part, numbered from 1. Parts go in order; each has
// the PartSize of the session, the last one the rest. When it returns without
// an error the part is stored durably. Sending a part again is safe.
func (c *Client) PutUploadPart(ctx context.Context, id string, number int, data []byte) (*api.UploadSession, error) {
	sum := sha256.Sum256(data)
	h := http.Header{}
	h.Set("Content-Type", "application/octet-stream")
	h.Set(api.HeaderSHA256, hex.EncodeToString(sum[:]))
	var s api.UploadSession
	err := c.call(ctx, request{
		method: http.MethodPut, route: uploadRoute(id) + "/parts/" + strconv.Itoa(number), header: h,
		body: bytes.NewReader(data), size: int64(len(data)), idempotent: true,
	}, &s)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// CompleteUpload turns a fully sent session into the object and reports
// whether the object is new. sha256Hex is the digest of the whole content; it
// may be "" if StartUpload was given one. Repeating it is safe and returns
// the same answer for as long as the server remembers the session.
//
// Conditions of StartUpload are checked now: a failed CreateOnly is
// already_exists, a failed IfRevision precondition_failed. The session
// survives a failure; end it with AbortUpload if there is no point in trying
// again.
func (c *Client) CompleteUpload(ctx context.Context, id, sha256Hex string) (*api.Object, bool, error) {
	b, err := jsonBody(api.CompleteUploadRequest{SHA256: sha256Hex})
	if err != nil {
		return nil, false, err
	}
	res, err := c.send(ctx, request{method: http.MethodPost, route: uploadRoute(id) + "/complete", jsonBody: b, idempotent: true, bufferResponse: true})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = res.Body.Close() }()
	var o api.Object
	if err := decodeJSON(res.Body, &o); err != nil {
		return nil, false, err
	}
	return &o, res.StatusCode == http.StatusCreated, nil
}

// AbortUpload ends a session and discards what the server has received. A
// session that is already gone is not an error.
func (c *Client) AbortUpload(ctx context.Context, id string) error {
	err := c.call(ctx, request{method: http.MethodDelete, route: uploadRoute(id), idempotent: true}, nil)
	if api.IsCode(err, api.CodeNotFound) {
		return nil
	}
	return err
}

// ResumeOptions are the optional parts of ResumeUpload.
type ResumeOptions struct {
	// SHA256 is the hex digest of the whole source if the caller knows it;
	// otherwise ResumeUpload reads the source once to compute it.
	SHA256 string
	// Progress, if set, is called with the number of bytes the server has,
	// first with what it had before this call.
	Progress func(received int64)
}

// ResumeUpload sends whatever the server does not have yet from src, which
// holds the complete content, and completes the session. It works for a fresh
// session as well as for one that was interrupted at any point, a completed
// one included, whose result it returns.
//
// Each request is retried like any idempotent one. If the call still fails
// with an error for which Resumable is true, call it again later; otherwise
// the session will not succeed and should be aborted. One part is held in
// memory at a time.
func (c *Client) ResumeUpload(ctx context.Context, id string, src io.ReaderAt, opts ResumeOptions) (*api.Object, bool, error) {
	s, err := c.GetUpload(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if s.Completed {
		return s.Object, s.Created, nil
	}
	if s.PartSize <= 0 {
		return nil, false, fmt.Errorf("the server announced an invalid part size %d", s.PartSize)
	}
	sum := strings.ToLower(opts.SHA256)
	if sum == "" {
		h := sha256.New()
		if n, err := io.Copy(h, io.NewSectionReader(src, 0, s.Size)); err != nil {
			return nil, false, fmt.Errorf("read upload source: %w", err)
		} else if n != s.Size {
			return nil, false, fmt.Errorf("%w: it has %d bytes instead of %d", ErrSourceChanged, n, s.Size)
		}
		sum = hex.EncodeToString(h.Sum(nil))
	}
	if s.SHA256 != "" && s.SHA256 != sum {
		return nil, false, ErrSourceChanged
	}
	report := func(s *api.UploadSession) {
		if opts.Progress != nil {
			opts.Progress(s.ReceivedBytes)
		}
	}
	buf := make([]byte, min(s.PartSize, s.Size))
	for retreats := 0; ; retreats++ {
		o, created, err := c.sendParts(ctx, s, src, sum, buf, report)
		if !api.IsCode(err, api.CodeConflict) || retreats == maxRetreats {
			return o, created, err
		}
		// The server is at another part than we thought. After a power
		// failure it may have lost its record of the last ones, and another
		// process may be sending the same upload. Ask and go on from there.
		if s, err = c.GetUpload(ctx, id); err != nil {
			return nil, false, err
		}
		if s.Completed {
			return s.Object, s.Created, nil
		}
	}
}

// maxRetreats bounds how often one ResumeUpload lets the server correct it.
const maxRetreats = 3

// sendParts sends the parts that s lacks and completes the session.
func (c *Client) sendParts(ctx context.Context, s *api.UploadSession, src io.ReaderAt, sum string, buf []byte,
	report func(*api.UploadSession)) (*api.Object, bool, error) {
	report(s)
	for parts := s.Parts(); s.ReceivedParts < parts; report(s) {
		number := s.ReceivedParts + 1
		data := buf[:s.PartLength(number)]
		if n, err := src.ReadAt(data, int64(number-1)*s.PartSize); n < len(data) {
			if err == nil || errors.Is(err, io.EOF) {
				err = ErrSourceChanged
			}
			return nil, false, fmt.Errorf("read upload source: %w", err)
		}
		next, err := c.PutUploadPart(ctx, s.ID, number, data)
		if err != nil {
			return nil, false, err
		}
		if next.Completed {
			return next.Object, next.Created, nil // by another process
		}
		if next.ReceivedParts < number {
			return nil, false, fmt.Errorf("the server did not record part %d", number)
		}
		s = next
	}
	return c.CompleteUpload(ctx, s.ID, sum)
}

// Resumable reports whether an upload that failed with err can go on with
// another ResumeUpload: the network or the server failed, not the upload.
func Resumable(err error) bool {
	var ne *NetworkError
	if errors.As(err, &ne) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ae *api.Error
	if !errors.As(err, &ae) {
		return false
	}
	// The server gave up on a body that stalled.
	interrupted, _ := ae.Details["interrupted"].(bool)
	return interrupted || ae.Status() == http.StatusTooManyRequests || ae.Status() >= 500
}
