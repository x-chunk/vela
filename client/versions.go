package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"go.xchunk.org/vela/api"
)

// Previous versions of files (docs/SPEC-versions.md). Servers announce them
// with features.versions; older ones answer 404 to every method here.

// VersionOptions select a page of ListVersions.
type VersionOptions struct {
	// Limit is the page size (server default 200, maximum 1000).
	Limit  int
	Cursor string
}

func versionRoute(id string) string { return api.RouteVersions + "/" + url.PathEscape(id) }

// ListVersions lists the previous versions of the file at path, newest
// first. The current content is not among them.
func (c *Client) ListVersions(ctx context.Context, path string, opts VersionOptions) (*api.VersionList, error) {
	q := url.Values{"path": {strings.TrimLeft(path, "/")}}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	}
	var out api.VersionList
	if err := c.call(ctx, request{method: http.MethodGet, route: api.RouteVersions, query: q, idempotent: true}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListAllVersions follows cursors and returns every version of a file.
func (c *Client) ListAllVersions(ctx context.Context, path string) (*api.VersionList, error) {
	var all *api.VersionList
	opts := VersionOptions{Limit: 1000}
	for {
		page, err := c.ListVersions(ctx, path, opts)
		if err != nil {
			return nil, err
		}
		if all == nil {
			all = page
		} else {
			all.Versions = append(all.Versions, page.Versions...)
		}
		if page.NextCursor == "" {
			all.NextCursor = ""
			return all, nil
		}
		opts.Cursor = page.NextCursor
	}
}

// StatVersion returns the metadata of one version.
func (c *Client) StatVersion(ctx context.Context, id string) (*api.Version, error) {
	var v api.Version
	if err := c.call(ctx, request{method: http.MethodGet, route: versionRoute(id), idempotent: true}, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// DownloadVersion opens the content of a version. The caller must close the
// reader.
func (c *Client) DownloadVersion(ctx context.Context, id string) (io.ReadCloser, *DownloadInfo, error) {
	return c.download(ctx, versionRoute(id)+"/content")
}

// RestoreVersion makes a version the current content of its file again; the
// content it replaces becomes a version. When ifRevision is non-zero the
// restore only applies to that revision of the file. It is not retried
// automatically: a restored version no longer exists under its ID, so a retry
// after a lost response would report not_found.
func (c *Client) RestoreVersion(ctx context.Context, id string, ifRevision int64) (*api.Object, error) {
	h := http.Header{}
	if ifRevision != 0 {
		h.Set("If-Match", api.FormatRevisionETag(ifRevision))
	}
	var o api.Object
	if err := c.call(ctx, request{method: http.MethodPost, route: versionRoute(id) + "/restore", header: h}, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// PurgeVersion permanently deletes one version (admin).
func (c *Client) PurgeVersion(ctx context.Context, id string) error {
	return c.call(ctx, request{method: http.MethodDelete, route: versionRoute(id), idempotent: true}, nil)
}

// PurgeVersions permanently deletes every version of the file at path and
// keeps its current content (admin).
func (c *Client) PurgeVersions(ctx context.Context, path string) (*api.PurgeVersionsResponse, error) {
	q := url.Values{"path": {strings.TrimLeft(path, "/")}}
	var out api.PurgeVersionsResponse
	if err := c.call(ctx, request{method: http.MethodDelete, route: api.RouteVersions, query: q, idempotent: true}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
