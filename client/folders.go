package client

import (
	"context"
	"net/http"

	"go.xchunk.org/vela/api"
)

// Empty directories (docs/SPEC-folders.md). Servers announce them with
// features.empty_dirs; older ones answer 404 to every method here. A
// directory that holds files exists without being created.

// CreateFolder makes a directory exist even without files and reports
// whether it did not exist at all before. Creating one that exists is not an
// error, so the request is retried. A file at the path or above it is
// path_conflict.
func (c *Client) CreateFolder(ctx context.Context, path string) (*api.Folder, bool, error) {
	prefix, err := api.CleanFolderPath(path)
	if err != nil {
		return nil, false, err
	}
	res, tries, err := c.sendN(ctx, request{method: http.MethodPut, route: api.FolderRoute(prefix), idempotent: true, bufferResponse: true})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = res.Body.Close() }()
	var f api.Folder
	if err := decodeJSON(res.Body, &f); err != nil {
		return nil, false, err
	}
	// After a retry nobody can tell who created it: the lost first attempt
	// or someone else. An empty directory was most likely ours.
	return &f, res.StatusCode == http.StatusCreated || tries > 1 && f.Empty, nil
}

// GetFolder describes a directory; one that does not exist is not_found.
func (c *Client) GetFolder(ctx context.Context, path string) (*api.Folder, error) {
	prefix, err := api.CleanPrefix(path)
	if err != nil {
		return nil, err
	}
	var f api.Folder
	if err := c.call(ctx, request{method: http.MethodGet, route: api.FolderRoute(prefix), idempotent: true}, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// RemoveFolder removes an explicitly created directory that holds nothing.
// Otherwise it fails with directory_not_empty, or with not_found if there is
// no such directory. Nothing goes to the trash.
func (c *Client) RemoveFolder(ctx context.Context, path string) error {
	prefix, err := api.CleanFolderPath(path)
	if err != nil {
		return err
	}
	res, tries, err := c.sendN(ctx, request{method: http.MethodDelete, route: api.FolderRoute(prefix), idempotent: true, bufferResponse: true})
	if err != nil {
		if tries > 1 && api.IsCode(err, api.CodeNotFound) {
			return nil // the lost first attempt removed it
		}
		return err
	}
	return res.Body.Close()
}
