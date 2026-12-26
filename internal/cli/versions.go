package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
	"go.xchunk.org/vela/internal/cli/output"
	"go.xchunk.org/vela/internal/ids"
)

func (a *App) versionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use: "versions", Short: "List, download, restore or purge previous versions of a file",
		Long: "The server keeps the content that an upload, an edit or a restore replaces as a previous\n" +
			"version of the file, up to a number and an age set by its operator (see vela whoami --json).\n" +
			"Versions follow the file when it is renamed, and are deleted for good with it.",
	}
	cmd.AddCommand(a.versionsLsCommand(), a.versionsGetCommand(), a.versionsRestoreCommand(), a.versionsPurgeCommand())
	return cmd
}

// versionsClient returns a client for a server that knows versions.
func (a *App) versionsClient(ctx context.Context) (*client.Client, *api.Info, error) {
	c, _, err := a.client()
	if err != nil {
		return nil, nil, err
	}
	info, err := requireFeature(ctx, c, func(f api.Features) bool { return f.Versions }, "previous versions")
	return c, info, err
}

// findVersion resolves a command line argument: a version ID, or the path
// of a file, which means its newest version.
func findVersion(ctx context.Context, c *client.Client, arg string) (*api.Version, error) {
	if id := strings.ToLower(arg); ids.Valid(id) {
		return c.StatVersion(ctx, id)
	}
	path, err := remotePath(arg)
	if err != nil {
		return nil, err
	}
	l, err := c.ListVersions(ctx, path, client.VersionOptions{Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(l.Versions) == 0 {
		return nil, &cliError{code: exitNotFound, slug: string(api.CodeNotFound), msg: path + " has no previous versions"}
	}
	return &l.Versions[0], nil
}

func (a *App) versionsLsCommand() *cobra.Command {
	return &cobra.Command{
		Use: "ls PATH", Short: "List the previous versions of a file, newest first",
		Args: exactArgs(1), ValidArgsFunction: a.completeRemote(),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := remotePath(args[0])
			if err != nil {
				return err
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, info, err := a.versionsClient(ctx)
			if err != nil {
				return err
			}
			l, err := c.ListAllVersions(ctx, path)
			if err != nil {
				return a.notFoundHint(ctx, c, err, path)
			}
			if a.jsonOut {
				return a.printer.JSONValue(l)
			}
			if len(l.Versions) == 0 {
				a.printer.Infof("%s has no previous versions.", l.Path)
				if info.Limits.MaxVersions == api.VersionsOff {
					a.printer.Infof("The server does not keep versions.")
				}
				return nil
			}
			rows := make([][]any, 0, len(l.Versions))
			for _, v := range l.Versions {
				rows = append(rows, []any{v.ID, output.Time(v.ReplacedAt), output.Time(v.PurgeAt), output.Size(v.Size), v.SHA256[:min(12, len(v.SHA256))]})
			}
			a.printer.Table([]string{"ID", "REPLACED", "PURGED AT", "SIZE", "SHA-256"}, rows)
			return nil
		},
	}
}

func (a *App) versionsGetCommand() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use: "get ID|PATH [LOCAL]", Short: "Download a previous version",
		Long: "Download a version by its ID, or the newest previous version of the file at PATH, to the\n" +
			"current directory by default (\"-\" for stdout). The local name is the file's current one.",
		Example: "  vela versions get notes/todo.md - | diff - todo.md\n  vela versions get 01jb6z... old.md",
		Args:    rangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			local := ""
			if len(args) == 2 {
				local = args[1]
			}
			if local == "-" && a.jsonOut {
				return errStreamJSON("versions get ... -")
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, _, err := a.versionsClient(ctx)
			if err != nil {
				return err
			}
			v, err := findVersion(ctx, c, args[0])
			if err != nil {
				return err
			}
			src := downloadSource{path: v.Path, size: v.Size, sha256: v.SHA256}
			src.open = func(ctx context.Context) (io.ReadCloser, *client.DownloadInfo, error) {
				return c.DownloadVersion(ctx, v.ID)
			}
			if local == "-" {
				return a.download(ctx, src, a.Out, false)
			}
			root, name, err := openTarget(local, api.BaseName(v.Path))
			if err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
			if err := a.downloadFile(ctx, src, root, name, force); err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(v)
			}
			a.printer.Infof("%s (version %s) -> %s (%s)", v.Path, v.ID, filepath.Join(root.Name(), name), output.Size(v.Size))
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing local file")
	return cmd
}

func (a *App) versionsRestoreCommand() *cobra.Command {
	return &cobra.Command{
		Use: "restore ID|PATH", Short: "Make a previous version the current content again",
		Long: "Restore a version by its ID, or the newest previous version of the file at PATH, which\n" +
			"undoes the last change. Only the content changes: URLs, links, tags and other metadata\n" +
			"stay. The content it replaces becomes a version, so a restore can be undone too.",
		Example: "  vela versions restore notes/todo.md\n  vela versions restore 01jb6z...",
		Args:    exactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, _, err := a.versionsClient(ctx)
			if err != nil {
				return err
			}
			v, err := findVersion(ctx, c, args[0])
			if err != nil {
				return err
			}
			o, err := c.RestoreVersion(ctx, v.ID, 0)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(o)
			}
			a.printer.Printf("Restored %s to version %s (%s)\n", o.Path, v.ID, output.Size(o.Size))
			return nil
		},
	}
}

func (a *App) versionsPurgeCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use: "purge ID...|PATH", Short: "Permanently delete previous versions (admin)",
		Long: "Permanently delete the given versions, or every previous version of the file at PATH. The\n" +
			"current content stays. This cannot be undone and asks for confirmation unless -y is given.",
		Example: "  vela versions purge 01jb6z...\n  vela versions purge secrets/token.txt -y",
		Args:    minArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			versionIDs := make([]string, 0, len(args))
			for _, arg := range args {
				if id := strings.ToLower(arg); ids.Valid(id) {
					versionIDs = append(versionIDs, id)
				}
			}
			byPath := len(args) == 1 && len(versionIDs) == 0
			if !byPath && len(versionIDs) != len(args) {
				return usagef("give either version IDs or the path of one file")
			}
			q := fmt.Sprintf("Permanently delete %d version(s)?", len(args))
			path := ""
			if byPath {
				var err error
				if path, err = remotePath(args[0]); err != nil {
					return err
				}
				q = "Permanently delete every previous version of " + path + "?"
			}
			if err := a.confirm(q, yes); err != nil {
				return err
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, _, err := a.versionsClient(ctx)
			if err != nil {
				return err
			}
			res := &api.PurgeVersionsResponse{Purged: len(versionIDs)}
			if byPath {
				if res, err = c.PurgeVersions(ctx, path); err != nil {
					return a.notFoundHint(ctx, c, err, path)
				}
			} else {
				errs := make([]error, len(versionIDs))
				for i, id := range versionIDs {
					errs[i] = c.PurgeVersion(ctx, id)
				}
				if err := batchResult("purge", len(versionIDs), errs, versionIDs); err != nil {
					return err
				}
			}
			if a.jsonOut {
				return a.printer.JSONValue(res)
			}
			a.printer.Printf("Purged %d version(s).\n", res.Purged)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}
