package cli

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// editBuffer is the file the user's editor works on. It lives in a private
// temporary directory and is named after the remote file when that name is
// short, so the editor picks the right syntax highlighting; a long name is
// replaced by "content" with the original extension, because prefixes or
// suffixes added to a name at the filesystem's limit would make it too long.
type editBuffer struct {
	dir  string
	path string
}

// newEditBuffer creates the buffer for a remote path with initial content.
// The file is readable by its owner only: it may hold a private object.
func newEditBuffer(remote string, content []byte) (*editBuffer, error) {
	dir, err := os.MkdirTemp("", "vela-edit-*")
	if err != nil {
		return nil, err
	}
	b := &editBuffer{dir: dir, path: filepath.Join(dir, editName(path.Base(remote)))}
	if err := os.WriteFile(b.path, content, 0o600); err != nil {
		b.remove()
		return nil, err
	}
	return b, nil
}

// remove deletes the buffer and its directory.
func (b *editBuffer) remove() { _ = os.RemoveAll(b.dir) }

// read returns the buffer's content, failing beyond limit bytes.
func (b *editBuffer) read(ctx context.Context, limit int64) ([]byte, error) {
	f, err := os.Open(b.path) // #nosec G304 -- our own temporary file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readLimited(ctx, f, limit)
}

// runEditor opens file in $VISUAL, $EDITOR or vi and waits for the editor
// to exit.
func (a *App) runEditor(ctx context.Context, file string) error {
	editor := strings.TrimSpace(a.env("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(a.env("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	// $EDITOR may carry arguments, as in "code --wait".
	parts := strings.Fields(editor)
	if err := a.Run(ctx, nil, true, parts[0], append(parts[1:], file)...); err != nil {
		if ctx.Err() != nil {
			return timedOut(ctx)
		}
		return fmt.Errorf("run editor %q: %w", editor, err)
	}
	return nil
}

// editName picks the editor's file name for a remote base name.
func editName(base string) string {
	const maxName, maxExt = 64, 16
	if len(base) <= maxName {
		return base
	}
	if ext := path.Ext(base); len(ext) <= maxExt {
		return "content" + ext
	}
	return "content"
}
