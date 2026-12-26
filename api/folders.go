package api

import (
	"fmt"
	"strings"
)

// PlaceholderName is the name of the hidden empty object that keeps an
// explicitly created directory alive while it holds no files
// (docs/SPEC-folders.md). Only objects the server created for this purpose
// are hidden; an uploaded file with the same name is an ordinary file.
const PlaceholderName = ".velakeep"

// Folder describes a directory as such, apart from what it contains.
type Folder struct {
	// Path ends with a slash; "" is the root.
	Path string `json:"path"`
	// Explicit is true for a directory that was created on its own and
	// therefore stays when its last file is gone.
	Explicit bool `json:"explicit"`
	// Empty is true when it holds neither files nor other directories.
	Empty bool `json:"empty"`
}

// CleanFolderPath normalizes the path of a directory to create or remove:
// any prefix but the root, short enough to hold the placeholder, and without
// a segment that would itself be mistaken for one.
func CleanFolderPath(raw string) (string, error) {
	p, err := CleanPrefix(raw)
	if err != nil {
		return "", err
	}
	if p == "" {
		return "", pathErr(raw, "the root directory always exists")
	}
	for _, seg := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if seg == PlaceholderName {
			return "", pathErr(raw, fmt.Sprintf("%q is a reserved name for directories", seg))
		}
	}
	if _, err := CleanObjectPath(p + PlaceholderName); err != nil {
		return "", pathErr(raw, "too long for a directory")
	}
	return p, nil
}

// FolderRoute returns the API path of a directory.
func FolderRoute(prefix string) string { return RouteFolders + "/" + EscapePath(prefix) }
