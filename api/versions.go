package api

import "time"

// Version is earlier content of a file, kept when the content was replaced
// (docs/SPEC-versions.md). A version belongs to the file by ID, so it follows
// renames and moves and disappears for good together with the file.
type Version struct {
	ID       string `json:"id"`
	ObjectID string `json:"object_id"`
	// Path is the current path of the file, not the one it had when the
	// content was replaced.
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
	// ModifiedAt is the modification time that belongs to this content.
	ModifiedAt time.Time `json:"modified_at"`
	// ReplacedAt is when newer content took this version's place.
	ReplacedAt time.Time `json:"replaced_at"`
	// PurgeAt is when the version is deleted automatically. A file with
	// more versions than the server keeps loses its oldest ones earlier.
	PurgeAt time.Time `json:"purge_at"`
}

// VersionList is the response of GET /api/v1/versions, newest first. The
// current content of the file is not a version and is not listed.
type VersionList struct {
	Path       string    `json:"path"`
	ObjectID   string    `json:"object_id"`
	Versions   []Version `json:"versions"`
	NextCursor string    `json:"next_cursor"`
}

// PurgeVersionsResponse is the response of DELETE /api/v1/versions.
type PurgeVersionsResponse struct {
	Purged int `json:"purged"`
}

// Values of Limits.MaxVersions with a special meaning.
const (
	// VersionsOff means that replaced content is not kept.
	VersionsOff = 0
	// VersionsUnlimited means that only age limits the history of a file.
	VersionsUnlimited = -1
)
