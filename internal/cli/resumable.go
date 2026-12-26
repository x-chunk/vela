package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/cli/output"
	"go.xchunk.org/vela/internal/units"
)

// resumableThreshold is the file size from which "vela put" uploads in
// resumable parts. Below four default parts, sending the whole file again
// after a failure is cheap, and one request beats six. Above it, a lost
// connection starts to cost real time, and proxies with body limits (often
// 100 MB) start to refuse single requests.
const resumableThreshold = 32 << 20

// maxStalls is how often a resumable upload is continued without any new
// part getting through before the command gives up. With the pauses between
// attempts it outlasts a restart of the server or a change of networks.
const maxStalls = 8

// uploadRef labels the session of an upload, so that repeating the command
// finds it on the server. It covers everything that makes the repetition the
// same upload: content, destination, metadata and conditions. expires is the
// expiry as the user wrote it.
func uploadRef(remote string, opts client.UploadOptions, expires string) string {
	opts.ExpiresAt = nil
	b, err := json.Marshal(struct {
		Remote, Expires string
		Opts            client.UploadOptions
	}{remote, expires, opts})
	if err != nil {
		return "" // cannot happen: the options are plain data
	}
	sum := sha256.Sum256(b)
	return "vela-put:" + hex.EncodeToString(sum[:])
}

// putResumable uploads src in parts, continuing an earlier attempt of the
// same upload if the server still has one.
func (a *App) putResumable(ctx context.Context, c *client.Client, remote string, src io.ReaderAt, opts client.UploadOptions, ref string, prog *output.Progress) (*api.Object, error) {
	opts.ClientRef = ref
	id, err := a.findOrStartUpload(ctx, c, remote, opts)
	if api.IsCode(err, api.CodeTooManyUploads) {
		a.printer.Infof("%s: the server is busy with other uploads; sending the file in one request", remote)
		body := io.Reader(io.NewSectionReader(src, 0, opts.Size))
		if prog != nil {
			body = prog.Reader(body)
		}
		o, _, err := c.Upload(ctx, remote, body, opts)
		return o, err
	}
	if err != nil {
		return nil, err
	}
	best, stalls, restarted := int64(-1), 0, false
	for {
		o, _, err := c.ResumeUpload(ctx, id, src, client.ResumeOptions{SHA256: opts.SHA256, Progress: func(received int64) {
			if received > best {
				best, stalls = received, 0
			}
			if prog != nil {
				prog.Set(received)
			}
		}})
		switch {
		case err == nil:
			return o, nil
		case api.IsCode(err, api.CodeNotFound) && !restarted:
			// The session expired or the server lost it: start over once.
			restarted, best = true, -1
			s, serr := c.StartUpload(ctx, remote, opts)
			if serr != nil {
				return nil, serr
			}
			id = s.ID
			continue
		case !client.Resumable(err):
			// Trying again cannot help, so do not leave the parts behind.
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = c.AbortUpload(cleanup, id)
			cancel()
			return nil, err
		}
		stalls++
		if ctx.Err() == nil && stalls < maxStalls {
			select {
			case <-ctx.Done():
			case <-time.After(a.stallBackoff(stalls)):
				continue
			}
		}
		if best > 0 {
			err = withHint(err, fmt.Sprintf("%s of %s are on the server; run the same command again to continue",
				units.FormatSize(best), units.FormatSize(opts.Size)))
		}
		return nil, err
	}
}

func (a *App) stallBackoff(n int) time.Duration {
	if a.RetryBackoff != nil {
		return a.RetryBackoff(n)
	}
	return min(time.Second<<(n-1), 15*time.Second)
}

func (a *App) findOrStartUpload(ctx context.Context, c *client.Client, remote string, opts client.UploadOptions) (string, error) {
	open, err := c.ListUploads(ctx, remote)
	if err != nil {
		return "", err
	}
	for _, s := range open {
		if opts.ClientRef != "" && s.ClientRef == opts.ClientRef && s.Size == opts.Size && s.SHA256 == opts.SHA256 {
			a.printer.Infof("%s: continuing an interrupted upload at %s of %s", remote, units.FormatSize(s.ReceivedBytes), units.FormatSize(s.Size))
			return s.ID, nil
		}
	}
	s, err := c.StartUpload(ctx, remote, opts)
	if err != nil {
		return "", err
	}
	return s.ID, nil
}

func (a *App) uploadsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "uploads", Short: "List or discard unfinished uploads",
		Long: "\"vela put\" sends large files in parts. When it is interrupted, the server keeps the parts\n" +
			"for a while (a day by default), and the same command continues where it stopped.",
	}
	cmd.AddCommand(a.uploadsLsCommand(), a.uploadsRmCommand())
	return cmd
}

func (a *App) uploadsClient(ctx context.Context) (*client.Client, error) {
	c, _, err := a.client()
	if err != nil {
		return nil, err
	}
	_, err = requireFeature(ctx, c, func(f api.Features) bool { return f.ResumableUploads }, "resumable uploads")
	return c, err
}

func (a *App) uploadsLsCommand() *cobra.Command {
	return &cobra.Command{
		Use: "ls [PATH]", Short: "List unfinished uploads, oldest first", Args: rangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := ""
			if len(args) == 1 {
				var err error
				if path, err = remotePath(args[0]); err != nil {
					return err
				}
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, err := a.uploadsClient(ctx)
			if err != nil {
				return err
			}
			open, err := c.ListUploads(ctx, path)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(api.UploadList{Uploads: open})
			}
			if len(open) == 0 {
				a.printer.Infof("No unfinished uploads.")
				return nil
			}
			rows := make([][]any, 0, len(open))
			for _, s := range open {
				rows = append(rows, []any{s.ID, output.Time(s.CreatedAt), output.Time(s.ExpiresAt), output.Size(s.ReceivedBytes) + " / " + output.Size(s.Size), s.Path})
			}
			a.printer.Table([]string{"ID", "STARTED", "EXPIRES", "RECEIVED", "PATH"}, rows)
			return nil
		},
	}
}

func (a *App) uploadsRmCommand() *cobra.Command {
	return &cobra.Command{
		Use: "rm ID...", Short: "Discard unfinished uploads", Args: minArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, err := a.uploadsClient(ctx)
			if err != nil {
				return err
			}
			errs := make([]error, len(args))
			for i, id := range args {
				if _, errs[i] = c.GetUpload(ctx, id); errs[i] == nil {
					errs[i] = c.AbortUpload(ctx, id)
				}
			}
			if err := batchResult("discard", len(args), errs, args); err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(map[string]int{"discarded": len(args)})
			}
			a.printer.Printf("Discarded %d upload(s).\n", len(args))
			return nil
		},
	}
}

// wantsResumable decides whether an upload goes through a session: large,
// with a known size, to a server that supports it.
func (a *App) wantsResumable(ctx context.Context, c *client.Client, plan []putItem) (bool, error) {
	for _, it := range plan {
		if !it.stdin && it.Size >= a.resumeFrom() {
			info, err := c.Info(ctx)
			if err != nil {
				return false, err
			}
			return info.Features.ResumableUploads, nil
		}
	}
	return false, nil
}

func (a *App) resumeFrom() int64 {
	if a.ResumeFrom > 0 {
		return a.ResumeFrom
	}
	return resumableThreshold
}
