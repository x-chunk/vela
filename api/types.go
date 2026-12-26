package api

import "time"

// Object is the API representation of a stored file (spec section 10.2) or
// symlink (docs/SPEC-symlinks.md). Timestamps are UTC with second precision.
//
// Size, SHA256 and ContentType of a symlink are those of its live target, and
// zero values while it is broken.
type Object struct {
	ID          string      `json:"id"`
	Path        string      `json:"path"`
	Name        string      `json:"name"`
	Kind        ObjectKind  `json:"kind"`
	Size        int64       `json:"size"`
	SHA256      string      `json:"sha256"`
	ContentType string      `json:"content_type"`
	Disposition Disposition `json:"disposition"`
	Visibility  Visibility  `json:"visibility"`
	// EffectiveVisibility governs anonymous access. It equals Visibility for
	// a file; for a symlink it is the stricter of its own and its target's,
	// and private while the symlink is broken.
	EffectiveVisibility Visibility `json:"effective_visibility"`
	// Target describes the file a symlink refers to; nil for files.
	Target      *SymlinkTarget `json:"target"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Tags        []string       `json:"tags"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	// ModifiedAt is when the content changed, as told by the client that
	// wrote it, with millisecond precision; without that, it is the time of
	// the upload. Unlike UpdatedAt it does not change with the metadata or
	// the path. For a symlink it is the target's. Servers without
	// features.modified_at do not send it, which decodes as the zero time.
	ModifiedAt time.Time  `json:"modified_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	// Expired is true when ExpiresAt has passed but the janitor has not moved
	// the object to the trash yet. Expired objects are hidden from the public
	// side and from signed links but stay downloadable through the API.
	Expired  bool  `json:"expired"`
	Revision int64 `json:"revision"`
	// URL is the public URL, or nil when the object is effectively private.
	URL *string `json:"url"`
	// Placeholder marks the hidden object that keeps an empty directory
	// alive (docs/SPEC-folders.md). Only listings that ask for placeholders
	// contain them.
	Placeholder bool `json:"placeholder,omitempty"`
}

// Listing is the response of GET /api/v1/objects.
type Listing struct {
	Prefix string `json:"prefix"`
	// Dirs holds the immediate sub-directories (with a trailing slash) in
	// non-recursive mode and is always empty in recursive mode.
	Dirs       []string `json:"dirs"`
	Objects    []Object `json:"objects"`
	NextCursor string   `json:"next_cursor"`
	// Exists tells an empty directory from one that does not exist: it is
	// true when anything at all lies below Prefix, whether or not the filters
	// of the request match it. Servers without features.empty_dirs never set
	// it.
	Exists bool `json:"exists"`
}

// Content encodings accepted by POST /api/v1/objects.
const (
	EncodingUTF8   = "utf-8"
	EncodingBase64 = "base64"
)

// CreateObjectRequest is the body of POST /api/v1/objects, which creates a
// small object from inline content. Empty optional fields take server
// defaults.
type CreateObjectRequest struct {
	Path        string      `json:"path"`
	Content     string      `json:"content"`
	Encoding    string      `json:"encoding,omitempty"`
	ContentType string      `json:"content_type,omitempty"`
	Visibility  Visibility  `json:"visibility,omitempty"`
	Title       string      `json:"title,omitempty"`
	Description string      `json:"description,omitempty"`
	Tags        []string    `json:"tags,omitempty"`
	Disposition Disposition `json:"disposition,omitempty"`
	ExpiresAt   *time.Time  `json:"expires_at,omitempty"`
	// ModifiedAt needs features.modified_at; older servers reject it.
	ModifiedAt *time.Time `json:"modified_at,omitempty"`
}

// MoveRequest is the body of POST /api/v1/move. With Recursive set, From and
// To are prefixes ending with a slash.
type MoveRequest struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Overwrite bool   `json:"overwrite"`
	Recursive bool   `json:"recursive"`
	// Replace makes the content of the file From the new content of the
	// existing file To, which keeps its ID, metadata, links and history
	// (docs/SPEC-replace.md). Without a file at To it is a plain move. It
	// excludes Overwrite and Recursive.
	Replace bool `json:"replace,omitempty"`
	// FromRevision and ToRevision, when non-zero, are the expected revisions
	// of the objects at From and To in a non-recursive move.
	//
	// Servers without features.move_replace reject all three fields.
	FromRevision int64 `json:"from_revision,omitempty"`
	ToRevision   int64 `json:"to_revision,omitempty"`
}

// MoveResponse reports how many objects and directory policies were moved.
// The other fields are set only for requests that use Replace, FromRevision
// or ToRevision.
type MoveResponse struct {
	Moved         int `json:"moved"`
	PoliciesMoved int `json:"policies_moved"`
	// Replaced is true when To existed and got the content of From.
	Replaced bool `json:"replaced,omitempty"`
	// Object is the object now at To.
	Object *Object `json:"object,omitempty"`
	// TrashID is set when From had a history of its own: that history went
	// to the trash under this entry instead of being lost.
	TrashID string `json:"trash_id,omitempty"`
	// SymlinksAffected counts the symlinks within the key's prefix that
	// pointed at From and are broken now that Replace has consumed it.
	SymlinksAffected int `json:"symlinks_affected,omitempty"`
}

// DeleteResponse reports deleted objects. TrashIDs is empty for purges.
//
// Deleted counts files and symlinks. TrashIDs also holds the entries of the
// explicit directories that a recursive deletion took along, so restoring
// every ID brings back the whole tree.
type DeleteResponse struct {
	Deleted  int      `json:"deleted"`
	TrashIDs []string `json:"trash_ids"`
	// SymlinksAffected counts the symlinks within the key's prefix that the
	// deletion left broken.
	SymlinksAffected int `json:"symlinks_affected"`
}

// TrashEntry is an object in the trash. Object.Path equals OriginalPath and
// Object.URL is always nil because trashed objects are not served.
type TrashEntry struct {
	ID           string    `json:"id"`
	OriginalPath string    `json:"original_path"`
	DeletedAt    time.Time `json:"deleted_at"`
	PurgeAt      time.Time `json:"purge_at"`
	Object       Object    `json:"object"`
}

// TrashList is the response of GET /api/v1/trash.
type TrashList struct {
	Entries    []TrashEntry `json:"entries"`
	NextCursor string       `json:"next_cursor"`
}

// RestoreRequest is the body of POST /api/v1/trash/{id}/restore. An empty
// Path restores to the original location.
type RestoreRequest struct {
	Path      string `json:"path,omitempty"`
	Overwrite bool   `json:"overwrite"`
}

// PurgeResponse reports how many trash entries were permanently deleted.
type PurgeResponse struct {
	Purged int `json:"purged"`
	// SymlinksAffected counts the symlinks within the key's prefix whose
	// target is now gone for good.
	SymlinksAffected int `json:"symlinks_affected"`
}

// CreateLinkRequest is the body of POST /api/v1/links. Set at most one of TTL
// and ExpiresAt; with neither, the server default TTL applies.
type CreateLinkRequest struct {
	Path      string     `json:"path"`
	TTL       string     `json:"ttl,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Note      string     `json:"note,omitempty"`
}

// Link is a signed link record.
type Link struct {
	ID       string `json:"id"`
	ObjectID string `json:"object_id"`
	// Path is the object's current path. Links follow objects across moves, so
	// it can differ from the path the link was created for. It is empty when
	// the object is in the trash.
	Path string `json:"path"`
	// URL is nil when it can no longer be built because its signing key has
	// been destroyed (velad signing rotate --revoke-all).
	URL       *string    `json:"url"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	Note      string     `json:"note"`
}

// LinkList is the response of GET /api/v1/links.
type LinkList struct {
	Links []Link `json:"links"`
}

// KeyInfo describes the API key a request was authenticated with.
type KeyInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Scope  Scope  `json:"scope"`
	Prefix string `json:"prefix"`
}

// Limits reports server-side limits so that clients can fail early.
type Limits struct {
	MaxUploadBytes int64  `json:"max_upload_bytes"`
	MaxCreateBytes int64  `json:"max_create_bytes"`
	LinkDefaultTTL string `json:"link_default_ttl"`
	LinkMaxTTL     string `json:"link_max_ttl"`
	// MaxVersions is how many previous versions of a file the server keeps:
	// a positive number, VersionsOff or VersionsUnlimited. It is meaningful
	// only when Features.Versions is set.
	MaxVersions int `json:"max_versions"`
	// VersionRetention is how long a version is kept after it was replaced.
	VersionRetention string `json:"version_retention"`
	// UploadPartBytes is the part size of new resumable uploads and
	// UploadSessionTTL how long one may pause. Both are set only when
	// Features.ResumableUploads is.
	UploadPartBytes  int64  `json:"upload_part_bytes"`
	UploadSessionTTL string `json:"upload_session_ttl"`
}

// Info is the response of GET /api/v1/info.
type Info struct {
	ServerVersion string   `json:"server_version"`
	APIVersion    int      `json:"api_version"`
	PublicURL     string   `json:"public_url"`
	Key           KeyInfo  `json:"key"`
	Limits        Limits   `json:"limits"`
	Features      Features `json:"features"`
}

// Features lists optional capabilities of the server, so that a newer client
// can explain a missing feature instead of failing with a bare 404. Older
// servers omit the object, which decodes as every feature off.
type Features struct {
	Symlinks bool `json:"symlinks"`
	// SymlinkTreeSkip announces skip_symlinks and skip_conflicts on
	// recursive symlink requests; older servers ignore unknown fields.
	SymlinkTreeSkip bool `json:"symlink_tree_skip"`
	// TextEdits announces PATCH /api/v1/content/{path} (docs/SPEC-edits.md).
	TextEdits bool `json:"text_edits"`
	// Versions announces /api/v1/versions (docs/SPEC-versions.md). It says
	// that the endpoints exist; Limits.MaxVersions tells whether replaced
	// content is being kept.
	Versions bool `json:"versions"`
	// MoveReplace announces replace, from_revision and to_revision in
	// POST /api/v1/move (docs/SPEC-replace.md).
	MoveReplace bool `json:"move_replace"`
	// ModifiedAt announces modified_at on objects, uploads and patches
	// (docs/SPEC-modified-at.md).
	ModifiedAt bool `json:"modified_at"`
	// ResumableUploads announces /api/v1/uploads (docs/SPEC-uploads.md).
	ResumableUploads bool `json:"resumable_uploads"`
	// EmptyDirs announces /api/v1/folders, Listing.Exists and
	// include_placeholders (docs/SPEC-folders.md).
	EmptyDirs bool `json:"empty_dirs"`
}

// Health is the response of GET /healthz.
type Health struct {
	Status string `json:"status"`
}
