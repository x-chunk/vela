package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"go.xchunk.org/vela/api"
)

func (a *App) newCommand() *cobra.Command {
	var (
		m       metaFlags
		content string
		stdin   bool
		edit    bool
	)
	cmd := &cobra.Command{
		Use:   "new REMOTE [--content TEXT | --stdin | --edit]",
		Short: "Create a small file from text, stdin or an editor",
		Long: "Create a new file from raw content: a string, stdin, or $VISUAL/$EDITOR (vi by default).\n" +
			"An empty editor buffer cancels. Never overwrites; for large files use \"vela put\".",
		Example: "  vela new notes/todo.md --content '# Todo'\n" +
			"  echo hello | vela new hello.txt --stdin --public\n" +
			"  vela new notes/idea.md --edit",
		Args:              exactArgs(1),
		ValidArgsFunction: a.completeRemote(),
		RunE: func(cmd *cobra.Command, args []string) error {
			remote, err := remotePath(args[0])
			if err != nil {
				return err
			}
			sources := 0
			for _, b := range []bool{cmd.Flags().Changed("content"), stdin, edit} {
				if b {
					sources++
				}
			}
			if sources > 1 {
				return usagef("use only one of --content, --stdin and --edit")
			}
			if sources == 0 {
				// Piped input is the natural source; otherwise open an editor.
				if a.InIsTerminal() {
					edit = true
				} else {
					stdin = true
				}
			}
			// The timeout covers everything, including waiting for input
			// and for the editor.
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, s, err := a.client()
			if err != nil {
				return err
			}
			md, err := m.parse(cmd, s, a.Now())
			if err != nil {
				return err
			}
			// The server's limit bounds what is read, so an endless pipe
			// cannot exhaust memory before the server would refuse it.
			info, err := c.Info(ctx)
			if err != nil {
				return err
			}
			limit := info.Limits.MaxCreateBytes
			var data []byte
			switch {
			case stdin:
				if data, err = readLimited(ctx, a.In, limit); err != nil {
					return err
				}
			case edit:
				if data, err = a.editContent(ctx, remote, limit); err != nil {
					return err
				}
				if strings.TrimSpace(string(data)) == "" {
					return &cliError{code: exitError, slug: "aborted", msg: "aborted: the file is empty, nothing was created"}
				}
			default:
				data = []byte(content)
			}
			if int64(len(data)) > limit {
				return tooLarge(limit)
			}
			req := api.CreateObjectRequest{
				Path:        remote,
				ContentType: md.contentType,
				Visibility:  md.visibility,
				Tags:        md.tags,
				Disposition: md.disposition,
				ExpiresAt:   md.expiresAt,
			}
			if md.title != nil {
				req.Title = *md.title
			}
			if md.description != nil {
				req.Description = *md.description
			}
			if utf8.Valid(data) {
				req.Content, req.Encoding = string(data), api.EncodingUTF8
			} else {
				req.Content, req.Encoding = base64.StdEncoding.EncodeToString(data), api.EncodingBase64
			}
			o, err := c.Create(ctx, req)
			if err != nil {
				err = hintFor(err, api.CodeAlreadyExists, "\"vela new\" never overwrites; use \"vela put --force\"")
				err = hintFor(err, api.CodeIsSymlink, "remove the symlink with \"vela rm\" first")
				return hintFor(err, api.CodePayloadTooLarge, "use \"vela put\" for larger files")
			}
			if a.jsonOut {
				return a.printer.JSONValue(o)
			}
			a.printResultURL(*o)
			return nil
		},
	}
	m.register(cmd)
	cmd.Flags().StringVar(&content, "content", "", "file content")
	cmd.Flags().BoolVar(&stdin, "stdin", false, "read the content from stdin")
	cmd.Flags().BoolVar(&edit, "edit", false, "write the content in $VISUAL or $EDITOR")
	return cmd
}

// editContent opens the user's editor on an empty buffer and returns what
// was written, up to limit bytes.
func (a *App) editContent(ctx context.Context, remote string, limit int64) ([]byte, error) {
	b, err := newEditBuffer(remote, nil)
	if err != nil {
		return nil, err
	}
	defer b.remove()
	if err := a.runEditor(ctx, b.path); err != nil {
		return nil, err
	}
	return b.read(ctx, limit)
}

// readLimited reads at most limit bytes and fails if there is more. The read
// runs in the background so that it can be abandoned when ctx ends: reads
// from a terminal or pipe cannot be interrupted otherwise.
func readLimited(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r, limit+1))
		done <- result{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, timedOut(ctx)
	case res := <-done:
		if res.err != nil {
			return nil, fmt.Errorf("read content: %w", res.err)
		}
		if int64(len(res.data)) > limit {
			return nil, tooLarge(limit)
		}
		return res.data, nil
	}
}

func tooLarge(limit int64) error {
	return &cliError{code: exitError, slug: string(api.CodePayloadTooLarge),
		msg:  fmt.Sprintf("the content exceeds the server's limit of %d bytes for \"vela new\"", limit),
		hint: "use \"vela put\" for larger files"}
}

func timedOut(ctx context.Context) error {
	return &cliError{code: exitError, slug: "timeout", msg: "timed out waiting for the content", err: ctx.Err()}
}
