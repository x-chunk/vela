package service

import (
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"sync"
	"time"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/internal/content"
	"go.xchunk.org/vela/internal/domain"
)

// Resumable uploads (docs/SPEC-uploads.md). A session collects the content of
// one file in parts of a fixed size that arrive in order. Its row says how
// much is stored durably and carries the running SHA-256, so an upload can go
// on after a dropped connection, a new client process or a restart of velad.
// The object appears or changes only in the transaction that completes the
// session, under the same checks as a plain upload.
//
// Every step can be repeated after a lost response: a part that is already
// stored is acknowledged again, and a finished session keeps its answer.
//
// Resources: a request buffers at most one part and holds an upload slot
// while it does, and the number of unfinished sessions is limited, which
// bounds what they can occupy in storage.

const (
	// DefaultUploadPartSize passes through proxies that limit request
	// bodies and equals the default part size of the R2 backend.
	DefaultUploadPartSize = 8 << 20
	// DefaultUploadSessionTTL is how long a session may pause.
	DefaultUploadSessionTTL = 24 * time.Hour
	// MaxUploadSessionAge ends a session however active it is. R2 discards
	// multipart uploads after seven days unless configured otherwise.
	MaxUploadSessionAge = 7 * api.Day
	// DefaultMaxUploadSessions limits the unfinished sessions of a server.
	DefaultMaxUploadSessions = 32
	// abandonedPartsAge is the age at which stored parts without a session
	// are deleted.
	abandonedPartsAge = 24 * time.Hour
)

// uploadMeta converts a request to the metadata of an upload. The request
// that a session stores has been validated and normalized already.
func uploadMeta(req *api.CreateUploadRequest) metaInput {
	m := metaInput{
		visibility:  req.Visibility,
		title:       req.Title,
		description: req.Description,
		tags:        req.Tags,
		disposition: req.Disposition,
		contentType: req.ContentType,
		modified:    req.ModifiedAt,
	}
	switch {
	case req.ClearExpiry:
		m.expires = api.Null[time.Time]()
	case req.ExpiresAt != nil:
		m.expires = api.Some(*req.ExpiresAt)
	}
	return m
}

// uploadConditions are the preconditions of a session in the form plain
// uploads use.
func uploadConditions(req *api.CreateUploadRequest) UploadInput {
	return UploadInput{Path: req.Path, IfNoneMatch: req.CreateOnly, IfMatch: req.IfRevision}
}

func normalizeSHA256(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if b, err := hex.DecodeString(s); s != "" && (err != nil || len(b) != sha256.Size) {
		return "", invalidf("sha256 must be 64 hex characters")
	}
	return s, nil
}

// CreateUpload opens a session. Everything that can be checked without the
// content is checked now, so that a doomed upload fails before it is sent.
func (s *Service) CreateUpload(ctx context.Context, p Principal, req api.CreateUploadRequest) (api.UploadSession, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return api.UploadSession{}, err
	}
	path, err := api.CleanObjectPath(req.Path)
	if err != nil {
		return api.UploadSession{}, pathError(err)
	}
	if err := p.checkPath(path); err != nil {
		return api.UploadSession{}, err
	}
	req.Path = path
	switch {
	case req.Size < 0:
		return api.UploadSession{}, invalidf("size must not be negative")
	case req.Size > s.opts.MaxUpload:
		return api.UploadSession{}, newErr(ErrTooLarge, map[string]any{"limit_bytes": s.opts.MaxUpload},
			"content is %d bytes; the upload limit is %d bytes", req.Size, s.opts.MaxUpload)
	case req.IfRevision < 0:
		return api.UploadSession{}, invalidf("if_revision must not be negative")
	case req.ClearExpiry && req.ExpiresAt != nil:
		return api.UploadSession{}, invalidf("set either expires_at or clear_expiry, not both")
	}
	if req.SHA256, err = normalizeSHA256(req.SHA256); err != nil {
		return api.UploadSession{}, err
	}
	if err := api.ValidateClientRef(req.ClientRef); err != nil {
		return api.UploadSession{}, invalidf("%v", err)
	}
	m := uploadMeta(&req)
	if err := s.validateMeta(&m); err != nil {
		return api.UploadSession{}, err
	}
	req.ContentType, req.ModifiedAt = m.contentType, m.modified
	if m.expires.HasValue() {
		req.ExpiresAt = &m.expires.Value
	}
	if _, err := s.uploadTarget(ctx, s.store, path, uploadConditions(&req)); err != nil {
		return api.UploadSession{}, err
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return api.UploadSession{}, fmt.Errorf("encode upload request: %w", err)
	}
	state, err := sha256.New().(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return api.UploadSession{}, fmt.Errorf("encode hash state: %w", err)
	}
	// The limit is checked before anything is allocated and again in the
	// transaction. Expired sessions still count until they are cleaned up.
	if err := s.checkUploadLimit(ctx, s.store); errors.Is(err, ErrTooManyUploads) {
		if _, err := s.expireUploads(ctx, s.now()); err != nil {
			return api.UploadSession{}, err
		}
		if err := s.checkUploadLimit(ctx, s.store); err != nil {
			return api.UploadSession{}, err
		}
	} else if err != nil {
		return api.UploadSession{}, err
	}

	now := s.now()
	u := domain.Upload{
		ID: s.ids.New(), Path: path, Size: req.Size, PartSize: s.opts.UploadPartSize, BlobID: s.ids.New(),
		Request: encoded, ClientRef: req.ClientRef, HashState: state, CreatedBy: p.KeyID,
		CreatedAt: now, ExpiresAt: s.uploadExpiry(now, now),
	}
	if u.Token, err = s.blobs.BeginParts(ctx, u.BlobID); err != nil {
		return api.UploadSession{}, fmt.Errorf("begin upload: %w", err)
	}
	err = s.store.Update(ctx, func(w Writer) error {
		if err := s.checkUploadLimit(ctx, w); err != nil {
			return err
		}
		return w.InsertUpload(ctx, u)
	})
	if err != nil {
		s.abortParts(ctx, u)
		return api.UploadSession{}, err
	}
	return s.uploadDTO(u)
}

func (s *Service) checkUploadLimit(ctx context.Context, r Reader) error {
	n, err := r.CountOpenUploads(ctx)
	if err != nil {
		return err
	}
	if n >= s.opts.MaxUploadSessions {
		return newErr(ErrTooManyUploads, map[string]any{"limit": s.opts.MaxUploadSessions},
			"the server already holds %d unfinished uploads; finish or abort some, or upload in one request", n)
	}
	return nil
}

func (s *Service) uploadExpiry(created, now time.Time) time.Time {
	expires := now.Add(s.opts.UploadSessionTTL)
	if last := created.Add(MaxUploadSessionAge); expires.After(last) {
		return last
	}
	return expires
}

// uploadResult is the stored outcome of a finished session.
type uploadResult struct {
	Created bool       `json:"created"`
	Object  api.Object `json:"object"`
}

func (s *Service) uploadDTO(u domain.Upload) (api.UploadSession, error) {
	var req api.CreateUploadRequest
	if err := json.Unmarshal(u.Request, &req); err != nil {
		return api.UploadSession{}, fmt.Errorf("upload %s: corrupt request: %w", u.ID, err)
	}
	dto := api.UploadSession{
		ID:            u.ID,
		Path:          u.Path,
		Size:          u.Size,
		PartSize:      u.PartSize,
		ReceivedParts: u.ReceivedParts,
		ReceivedBytes: u.ReceivedBytes,
		SHA256:        req.SHA256,
		ClientRef:     u.ClientRef,
		CreatedAt:     u.CreatedAt.UTC().Truncate(time.Second),
		ExpiresAt:     u.ExpiresAt.UTC().Truncate(time.Second),
	}
	if u.CompletedAt != nil {
		var res uploadResult
		if err := json.Unmarshal(u.Result, &res); err != nil {
			return api.UploadSession{}, fmt.Errorf("upload %s: corrupt result: %w", u.ID, err)
		}
		dto.Completed, dto.Created, dto.Object = true, res.Created, &res.Object
	}
	return dto, nil
}

// uploadFor loads a session as p may see it. The scope and the key prefix
// apply to every request of a session, not only to the one that opened it;
// a session outside the prefix, or past its expiry, does not exist.
func (s *Service) uploadFor(ctx context.Context, r Reader, p Principal, id string) (domain.Upload, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return domain.Upload{}, err
	}
	u, err := r.UploadByID(ctx, id)
	if isNotFound(err) || (err == nil && (!api.IsWithin(u.Path, p.Prefix) || s.now().After(u.ExpiresAt))) {
		return domain.Upload{}, uploadNotFound(id)
	}
	return u, err
}

func uploadNotFound(id string) error {
	return notFoundf("upload not found (it may have expired; start a new one): %s", id)
}

// StatUpload returns the state of a session, finished ones included.
func (s *Service) StatUpload(ctx context.Context, p Principal, id string) (api.UploadSession, error) {
	u, err := s.uploadFor(ctx, s.store, p, id)
	if err != nil {
		return api.UploadSession{}, err
	}
	return s.uploadDTO(u)
}

// ListUploads lists the unfinished sessions the key can see, or those for
// one path.
func (s *Service) ListUploads(ctx context.Context, p Principal, rawPath string) (api.UploadList, error) {
	if err := p.require(api.ScopeRW); err != nil {
		return api.UploadList{}, err
	}
	path := ""
	if rawPath != "" {
		var err error
		if path, err = api.CleanObjectPath(rawPath); err != nil {
			return api.UploadList{}, pathError(err)
		}
		if err := p.checkPath(path); err != nil {
			return api.UploadList{}, err
		}
	}
	us, err := s.store.OpenUploads(ctx, p.Prefix, path)
	if err != nil {
		return api.UploadList{}, err
	}
	now := s.now()
	out := api.UploadList{Uploads: []api.UploadSession{}}
	for _, u := range us {
		if now.After(u.ExpiresAt) {
			continue
		}
		dto, err := s.uploadDTO(u)
		if err != nil {
			return api.UploadList{}, err
		}
		out.Uploads = append(out.Uploads, dto)
	}
	return out, nil
}

// UploadPartInput describes PUT /api/v1/uploads/{id}/parts/{number}.
type UploadPartInput struct {
	Number int
	Body   io.Reader
	// ContentLength is the declared body size, or -1 if unknown (chunked).
	ContentLength int64
	// SHA256 is the expected hex digest of the part, or "".
	SHA256 string
}

// PutUploadPart stores the next part of a session and returns its state. A
// part that the server already has is acknowledged without storing it again,
// so a client may repeat a part whose response it did not get; whether its
// bytes were the same is settled by the checksum of the whole content.
func (s *Service) PutUploadPart(ctx context.Context, p Principal, id string, in UploadPartInput) (api.UploadSession, error) {
	u, err := s.uploadFor(ctx, s.store, p, id)
	if err != nil {
		return api.UploadSession{}, err
	}
	if in.SHA256, err = normalizeSHA256(in.SHA256); err != nil {
		return api.UploadSession{}, err
	}
	dto := api.UploadSession{Size: u.Size, PartSize: u.PartSize}
	if in.Number < 1 || in.Number > dto.Parts() {
		return api.UploadSession{}, invalidf("part number must be between 1 and %d", dto.Parts())
	}
	want := dto.PartLength(in.Number)
	if in.ContentLength >= 0 && in.ContentLength != want {
		return api.UploadSession{}, invalidf("part %d must be %d bytes, not %d", in.Number, want, in.ContentLength)
	}
	if known, err := partKnown(u, in.Number); err != nil {
		return api.UploadSession{}, err
	} else if known {
		// Consume the body: closing the connection on a client that is
		// still sending would look like another network failure.
		_, _ = io.CopyN(io.Discard, in.Body, want)
		return s.uploadDTO(u)
	}

	// The part is read completely before anything is stored. A request that
	// stalls or dies therefore holds no lock on the session, and the client
	// can send the part again over a new connection.
	release, err := s.uploadSlot(ctx)
	if err != nil {
		return api.UploadSession{}, err
	}
	defer release()
	data := make([]byte, want)
	if _, err := io.ReadFull(in.Body, data); err != nil {
		return api.UploadSession{}, newErr(ErrUploadInterrupted, map[string]any{"interrupted": true}, "part %d ended before its %d bytes arrived", in.Number, want)
	}
	if n, _ := io.ReadFull(in.Body, make([]byte, 1)); n > 0 {
		return api.UploadSession{}, invalidf("part %d is longer than %d bytes", in.Number, want)
	}
	if sum := sha256.Sum256(data); !content.Matches(in.SHA256, hex.EncodeToString(sum[:])) {
		return api.UploadSession{}, newErr(ErrChecksumMismatch, map[string]any{"expected": in.SHA256, "actual": hex.EncodeToString(sum[:])},
			"checksum mismatch in part %d", in.Number)
	}

	unlock := s.sessions.lock(id)
	defer unlock()
	// The same part may have been stored meanwhile by another request.
	if u, err = s.uploadFor(ctx, s.store, p, id); err != nil {
		return api.UploadSession{}, err
	}
	if known, err := partKnown(u, in.Number); err != nil {
		return api.UploadSession{}, err
	} else if known {
		return s.uploadDTO(u)
	}
	h, err := resumeHash(u.HashState)
	if err != nil {
		// Written by a velad whose Go release encodes the state differently.
		return api.UploadSession{}, s.dropLostUpload(ctx, u, err)
	}
	_, _ = h.Write(data)
	if u.HashState, err = h.(encoding.BinaryMarshaler).MarshalBinary(); err != nil {
		return api.UploadSession{}, fmt.Errorf("encode hash state: %w", err)
	}
	if in.Number == 1 {
		sn := &sniffer{}
		_, _ = sn.Write(data)
		u.Sniff = sn.buf
	}
	token, err := s.blobs.PutPart(ctx, u.BlobID, u.Token, in.Number, u.ReceivedBytes, data)
	if errors.Is(err, content.ErrPartsLost) {
		return api.UploadSession{}, s.dropLostUpload(ctx, u, err)
	}
	if err != nil {
		return api.UploadSession{}, fmt.Errorf("store part: %w", err)
	}
	u.ReceivedParts, u.ReceivedBytes = in.Number, u.ReceivedBytes+want
	u.ExpiresAt = s.uploadExpiry(u.CreatedAt, s.now())
	err = s.store.Update(ctx, func(w Writer) error {
		return w.AdvanceUpload(ctx, u, content.Part{Number: in.Number, Size: want, Token: token})
	})
	if isNotFound(err) {
		return api.UploadSession{}, uploadNotFound(id) // aborted or expired meanwhile
	}
	if err != nil {
		return api.UploadSession{}, err
	}
	return s.uploadDTO(u)
}

// partKnown reports whether the session already has the part, and fails if
// parts before it are missing.
func partKnown(u domain.Upload, number int) (bool, error) {
	if u.CompletedAt != nil || number <= u.ReceivedParts {
		return true, nil
	}
	if number > u.ReceivedParts+1 {
		return false, newErr(ErrConflict, map[string]any{"received_parts": u.ReceivedParts, "received_bytes": u.ReceivedBytes},
			"parts must arrive in order: the next one is %d", u.ReceivedParts+1)
	}
	return false, nil
}

func resumeHash(state []byte) (hash.Hash, error) {
	h := sha256.New()
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state); err != nil {
		return nil, fmt.Errorf("restore hash state: %w", err)
	}
	return h, nil
}

// dropLostUpload ends a session that cannot continue because the backend no
// longer has its parts, for example after a bucket lifecycle rule, a restored
// backup or a switch of the backend. For the client it is the same as an
// expired session: the upload starts over.
func (s *Service) dropLostUpload(ctx context.Context, u domain.Upload, cause error) error {
	s.log.Warn("upload session cannot continue", "upload_id", u.ID, "received_bytes", u.ReceivedBytes, "error", cause)
	if err := s.dropUpload(ctx, u.ID, nil); err != nil && !isNotFound(err) {
		return err
	}
	return uploadNotFound(u.ID)
}

// CompleteUpload turns a fully received session into an object, under the
// conditions of a plain upload, and reports whether the object is new.
// Repeating it returns the first answer, even if the object has changed
// since: the client learns the revision that its own upload produced. On
// failure the session stays, so the client can fix the cause or abort it.
func (s *Service) CompleteUpload(ctx context.Context, p Principal, id string, req api.CompleteUploadRequest) (api.Object, bool, error) {
	sum, err := normalizeSHA256(req.SHA256)
	if err != nil {
		return api.Object{}, false, err
	}
	unlock := s.sessions.lock(id)
	defer unlock()
	u, err := s.uploadFor(ctx, s.store, p, id)
	if err != nil {
		return api.Object{}, false, err
	}
	dto, err := s.uploadDTO(u)
	if err != nil {
		return api.Object{}, false, err
	}
	if dto.Completed {
		return *dto.Object, dto.Created, nil
	}
	if u.ReceivedBytes != u.Size {
		return api.Object{}, false, newErr(ErrConflict, map[string]any{"received_parts": u.ReceivedParts, "received_bytes": u.ReceivedBytes},
			"the upload is incomplete: %d of %d bytes received", u.ReceivedBytes, u.Size)
	}
	if sum == "" && dto.SHA256 == "" {
		return api.Object{}, false, invalidf("sha256 of the whole content is required to complete an upload")
	}
	h, err := resumeHash(u.HashState)
	if err != nil {
		return api.Object{}, false, s.dropLostUpload(ctx, u, err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	for _, expected := range []string{sum, dto.SHA256} {
		if !content.Matches(expected, actual) {
			return api.Object{}, false, newErr(ErrChecksumMismatch, map[string]any{"expected": expected, "actual": actual},
				"checksum mismatch: expected %s, got %s", expected, actual)
		}
	}
	var stored api.CreateUploadRequest
	if err := json.Unmarshal(u.Request, &stored); err != nil {
		return api.Object{}, false, fmt.Errorf("upload %s: corrupt request: %w", u.ID, err)
	}
	m, in := uploadMeta(&stored), uploadConditions(&stored)
	if _, err := s.uploadTarget(ctx, s.store, u.Path, in); err != nil {
		return api.Object{}, false, err
	}
	parts, err := s.store.UploadParts(ctx, u.ID)
	if err != nil {
		return api.Object{}, false, err
	}
	// Publish the blob first, as every upload does. If the transaction then
	// fails, the session still owns the blob: a repeated completion finds it
	// published, and ending the session queues it for deletion.
	err = s.blobs.CompleteParts(ctx, u.BlobID, u.Token, parts, u.Size)
	if errors.Is(err, content.ErrPartsLost) {
		return api.Object{}, false, s.dropLostUpload(ctx, u, err)
	}
	if err != nil {
		return api.Object{}, false, fmt.Errorf("complete upload: %w", err)
	}
	now := s.now()
	var res uploadResult
	err = s.store.Update(ctx, func(w Writer) error {
		o, created, err := s.storeUpload(ctx, w, p, in, &m, blobInfo{id: u.BlobID, size: u.Size, sha256: actual, sniff: u.Sniff}, now)
		if err != nil {
			return err
		}
		res = uploadResult{Created: created, Object: s.objectDTO(o, p.Prefix, now)}
		encoded, err := json.Marshal(res)
		if err != nil {
			return fmt.Errorf("encode upload result: %w", err)
		}
		// Fails if the session was ended meanwhile, which also queued the
		// blob for deletion: the object must not be created then.
		err = w.FinishUpload(ctx, u.ID, encoded, now, now.Add(s.opts.UploadSessionTTL))
		if isNotFound(err) {
			return uploadNotFound(u.ID)
		}
		return err
	})
	if err != nil {
		return api.Object{}, false, err
	}
	return res.Object, res.Created, nil
}

// AbortUpload ends a session and discards what it received. A finished
// session only loses its record; the object stays.
func (s *Service) AbortUpload(ctx context.Context, p Principal, id string) error {
	unlock := s.sessions.lock(id)
	defer unlock()
	if _, err := s.uploadFor(ctx, s.store, p, id); err != nil {
		return err
	}
	if err := s.dropUpload(ctx, id, nil); isNotFound(err) {
		return uploadNotFound(id)
	} else if err != nil {
		return err
	}
	return nil
}

// dropUpload deletes a session row and releases its blob. The blob may have
// been published by a completion that failed afterwards, so it is queued for
// the collector like any other blob that loses its owner. The parts are
// discarded after the commit; if that fails, the janitor finds them. still,
// if not nil, is evaluated in the transaction and can veto the deletion.
func (s *Service) dropUpload(ctx context.Context, id string, still func(domain.Upload) bool) error {
	var u domain.Upload
	err := s.store.Update(ctx, func(w Writer) error {
		var err error
		if u, err = w.UploadByID(ctx, id); err != nil {
			return err
		}
		if still != nil && !still(u) {
			return domain.ErrNotFound
		}
		if err := w.DeleteUpload(ctx, id); err != nil {
			return err
		}
		if u.CompletedAt != nil {
			return nil // the object owns the blob
		}
		return s.queueBlob(ctx, w, u.BlobID, s.now())
	})
	if err != nil {
		return err
	}
	if u.CompletedAt == nil {
		s.abortParts(ctx, u)
	}
	return nil
}

// abortParts discards the parts of a session that has ended. Failure only
// leaves garbage for the janitor, so it is logged rather than returned.
func (s *Service) abortParts(ctx context.Context, u domain.Upload) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := s.blobs.AbortParts(ctx, u.BlobID, u.Token); err != nil {
		s.log.Warn("could not discard upload parts; the janitor will retry", "upload_id", u.ID, "error", err)
	}
}

// expireUploads ends the sessions whose time is up at now and forgets
// finished ones whose answer nobody needs any more.
func (s *Service) expireUploads(ctx context.Context, now time.Time) (int, error) {
	const batch = 100
	total := 0
	for {
		us, err := s.store.ExpiredUploads(ctx, now, batch)
		if err != nil || len(us) == 0 {
			return total, err
		}
		dropped := 0
		for _, u := range us {
			// The expiry is checked again in the transaction: a part may
			// have extended the session since the list was read.
			err := s.dropUpload(ctx, u.ID, func(u domain.Upload) bool { return now.After(u.ExpiresAt) })
			if isNotFound(err) {
				continue
			}
			if err != nil {
				return total, err
			}
			dropped++
		}
		total += dropped
		if len(us) < batch || dropped == 0 {
			return total, nil
		}
	}
}

// janitorParts discards stored parts that belong to no session: the
// leftovers of crashes and failed aborts. The parts of a live session are
// kept however old they are. The sessions are read before the backend is
// listed; one opened in between is protected by the age limit.
func (s *Service) janitorParts(ctx context.Context, now time.Time) (int, error) {
	open, err := s.store.OpenUploads(ctx, "", "")
	if err != nil {
		return 0, err
	}
	live := make(map[string]bool, len(open))
	for _, u := range open {
		live[u.BlobID] = true
	}
	return s.blobs.CleanParts(ctx, now.Add(-abandonedPartsAge), func(id string) bool { return live[id] })
}

// keyedMutex is a set of mutexes by key that exist only while in use.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyedLock{}
	}
	l := k.m[key]
	if l == nil {
		l = &keyedLock{}
		k.m[key] = l
	}
	l.refs++
	k.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}
