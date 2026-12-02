package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/units"
)

func (a *App) editCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "edit REMOTE [-y]",
		Short: "Edit a small text file in an editor",
		Long: "Edit an existing file in $VISUAL or $EDITOR (vi by default) and upload the result in\n" +
			"place: its ID, URLs, links and metadata stay. Only small UTF-8 text files can be edited\n" +
			"(the server's limit for \"vela new\"); use \"vela get\" and \"vela put --force\" for others.\n\n" +
			"The upload is confirmed first unless -y is given. It is refused if the file changed\n" +
			"on the server meanwhile; an unchanged or emptied buffer uploads nothing. Whenever an\n" +
			"edit is not uploaded, the edited copy is kept and its path printed.",
		Example: "  vela edit notes/todo.md\n" +
			"  EDITOR=nano vela edit config/app.toml -y",
		Args:              exactArgs(1),
		ValidArgsFunction: a.completeRemote(),
		RunE: func(cmd *cobra.Command, args []string) error {
			remote, err := remotePath(args[0])
			if err != nil {
				return err
			}
			// The timeout covers everything, including the editor.
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, _, err := a.client()
			if err != nil {
				return err
			}
			return a.edit(ctx, c, remote, yes)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "upload the changes without asking")
	return cmd
}

func (a *App) edit(ctx context.Context, c *client.Client, remote string, yes bool) error {
	info, err := c.Info(ctx)
	if err != nil {
		return err
	}
	limit := info.Limits.MaxCreateBytes
	o, err := c.Stat(ctx, remote)
	if err != nil {
		return hintFor(err, api.CodeNotFound, "create it with \"vela new --edit "+remote+"\"")
	}
	if err := editable(*o, limit); err != nil {
		return err
	}
	// The revision from Stat guards the upload. Content read below may
	// already be newer; the upload then fails as a conflict, which is safe.
	original, err := a.downloadText(ctx, c, remote, limit)
	if err != nil {
		return err
	}
	if !isText(original) {
		return notText(remote)
	}

	buf, err := newEditBuffer(remote, original)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			buf.remove()
		}
	}()
	if err := a.runEditor(ctx, buf.path); err != nil {
		return err
	}
	edited, err := buf.read(ctx, limit)
	if err != nil {
		return err
	}
	switch {
	case bytes.Equal(edited, original):
		a.printer.Infof("no changes: %s", remote)
		if a.jsonOut {
			return a.printer.JSONValue(o)
		}
		return nil
	case strings.TrimSpace(string(edited)) == "":
		return &cliError{code: exitError, slug: "aborted",
			msg:  "aborted: the file is empty, nothing was uploaded",
			hint: "to empty a file, upload an empty one with \"vela put --force\""}
	}

	// From here on the edit exists only in the buffer: every failure keeps
	// it and says where it is.
	kept := func(err error) error {
		keep = true
		return withHint(err, fmt.Sprintf("your version is kept in %s; upload it with: vela put --force %s %s",
			buf.path, shellArg(buf.path), shellArg(remote)))
	}
	if err := a.confirm("Upload changes to "+remote+"?", yes); err != nil {
		return kept(err)
	}
	sum := sha256.Sum256(edited)
	updated, _, err := c.Upload(ctx, remote, bytes.NewReader(edited), client.UploadOptions{
		Size: int64(len(edited)),
		// Without an explicit type the server would detect a new one,
		// although the edit changes neither the file's name nor its kind.
		ContentType: o.ContentType,
		SHA256:      hex.EncodeToString(sum[:]),
		IfRevision:  o.Revision,
	})
	if err != nil {
		if api.IsCode(err, api.CodePreconditionFailed) {
			err = &cliError{code: exitConflict, slug: string(api.CodePreconditionFailed),
				msg: remote + " changed on the server while it was being edited", err: err}
		}
		return kept(err)
	}
	if a.jsonOut {
		return a.printer.JSONValue(updated)
	}
	a.printResultURL(*updated)
	return nil
}

// editable refuses objects that cannot be edited before anything is
// downloaded or an editor is opened.
func editable(o api.Object, limit int64) error {
	if o.Kind == api.KindSymlink {
		// Content is never written through a symlink.
		e := &cliError{code: exitConflict, slug: string(api.CodeIsSymlink), msg: o.Path + " is a symlink"}
		if o.Target != nil && o.Target.Path != nil && o.Target.State == api.TargetOK {
			e.hint = "edit its target: vela edit " + *o.Target.Path
		}
		return e
	}
	if o.Size > limit {
		return &cliError{code: exitError, slug: string(api.CodePayloadTooLarge),
			msg: fmt.Sprintf("%s is %s, over the server's limit of %s for \"vela edit\"",
				o.Path, units.FormatSize(o.Size), units.FormatSize(limit)),
			hint: "use \"vela get\" and \"vela put --force\""}
	}
	return nil
}

// downloadText reads a file's content, failing beyond limit bytes.
func (a *App) downloadText(ctx context.Context, c *client.Client, remote string, limit int64) ([]byte, error) {
	body, _, err := c.Download(ctx, remote)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	b, err := readLimited(ctx, body, limit)
	var ce *cliError
	if errors.As(err, &ce) && ce.slug == string(api.CodePayloadTooLarge) {
		// The file grew after Stat; report it like an oversized one.
		return nil, editable(api.Object{Path: remote, Size: limit + 1}, limit)
	}
	return b, err
}

// isText reports whether content is UTF-8 text an editor can safely
// rewrite: editors may re-encode other bytes or drop NULs.
func isText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

func notText(remote string) error {
	return &cliError{code: exitError, slug: "not_text",
		msg:  remote + " is not a text file (UTF-8 without NUL bytes)",
		hint: "use \"vela get\" and \"vela put --force\""}
}

// shellArg quotes s for a POSIX shell when it is not a plain word, so that a
// printed command can be copied as it is.
func shellArg(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%=,", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
