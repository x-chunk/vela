package api

import (
	"fmt"
	"time"
)

// CreateUploadRequest is the body of POST /api/v1/uploads, which opens a
// resumable upload (docs/SPEC-uploads.md). Path and Size are required. The
// other fields mean what they do for PUT /api/v1/content: nil fields keep the
// current value when overwriting and take server defaults when creating.
type CreateUploadRequest struct {
	Path string `json:"path"`
	// Size is the exact size of the whole content.
	Size int64 `json:"size"`
	// SHA256 is the expected hex digest of the whole content. It must be
	// given here or on completion.
	SHA256 string `json:"sha256,omitempty"`
	// ClientRef is an opaque value of at most MaxClientRef printable ASCII
	// characters that the client can recognize the session by later.
	ClientRef   string       `json:"client_ref,omitempty"`
	ContentType string       `json:"content_type,omitempty"`
	Visibility  *Visibility  `json:"visibility,omitempty"`
	Title       *string      `json:"title,omitempty"`
	Description *string      `json:"description,omitempty"`
	Tags        *[]string    `json:"tags,omitempty"`
	Disposition *Disposition `json:"disposition,omitempty"`
	ExpiresAt   *time.Time   `json:"expires_at,omitempty"`
	// ClearExpiry removes an existing expiry.
	ClearExpiry bool       `json:"clear_expiry,omitempty"`
	ModifiedAt  *time.Time `json:"modified_at,omitempty"`
	// CreateOnly fails with already_exists instead of overwriting.
	CreateOnly bool `json:"create_only,omitempty"`
	// IfRevision, when non-zero, only overwrites that revision.
	IfRevision int64 `json:"if_revision,omitempty"`
}

// MaxClientRef is the maximum length of CreateUploadRequest.ClientRef.
const MaxClientRef = 128

// ValidateClientRef checks the length and the characters of a client_ref.
func ValidateClientRef(s string) error {
	if len(s) > MaxClientRef {
		return fmt.Errorf("client_ref is longer than %d characters", MaxClientRef)
	}
	for _, c := range []byte(s) {
		if c < 0x20 || c > 0x7e {
			return fmt.Errorf("client_ref may contain only printable ASCII characters")
		}
	}
	return nil
}

// UploadSession is the state of a resumable upload.
type UploadSession struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	// PartSize is the size of every part but the last, which holds the rest.
	PartSize int64 `json:"part_size"`
	// ReceivedParts and ReceivedBytes are what the server stores durably;
	// the next part to send is ReceivedParts+1.
	ReceivedParts int    `json:"received_parts"`
	ReceivedBytes int64  `json:"received_bytes"`
	SHA256        string `json:"sha256"`
	ClientRef     string `json:"client_ref"`
	// CreatedAt and ExpiresAt bound the session. Every part extends
	// ExpiresAt, up to a fixed maximum age.
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	// Completed is true once the object exists. Object is then the response
	// of the completion and Created tells whether the object was new.
	Completed bool    `json:"completed"`
	Created   bool    `json:"created,omitempty"`
	Object    *Object `json:"object,omitempty"`
}

// Parts returns the number of parts the content consists of.
func (s *UploadSession) Parts() int {
	if s.PartSize <= 0 {
		return 0
	}
	return int((s.Size + s.PartSize - 1) / s.PartSize)
}

// PartLength returns the size of part number, counted from 1.
func (s *UploadSession) PartLength(number int) int64 {
	return min(s.PartSize, s.Size-int64(number-1)*s.PartSize)
}

// UploadList is the response of GET /api/v1/uploads: the unfinished
// sessions, oldest first.
type UploadList struct {
	Uploads []UploadSession `json:"uploads"`
}

// CompleteUploadRequest is the body of POST /api/v1/uploads/{id}/complete.
type CompleteUploadRequest struct {
	// SHA256 is the hex digest of the whole content. It may be omitted if the
	// session was opened with one.
	SHA256 string `json:"sha256,omitempty"`
}
