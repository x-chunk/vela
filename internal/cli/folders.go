package cli

import (
	"context"

	"github.com/spf13/cobra"

	"go.xchunk.org/vela/api"
	"go.xchunk.org/vela/client"
)

func (a *App) foldersClient(ctx context.Context) (*client.Client, error) {
	c, _, err := a.client()
	if err != nil {
		return nil, err
	}
	_, err = requireFeature(ctx, c, func(f api.Features) bool { return f.EmptyDirs }, "empty directories")
	return c, err
}

// folderPaths validates every argument before the first request.
func folderPaths(args []string) ([]string, error) {
	paths := make([]string, len(args))
	for i, raw := range args {
		p, err := api.CleanFolderPath(raw)
		if err != nil {
			return nil, usageError(err)
		}
		paths[i] = p
	}
	return paths, nil
}

func (a *App) mkdirCommand() *cobra.Command {
	return &cobra.Command{
		Use: "mkdir DIR...", Short: "Create empty directories",
		Long: "Create directories that exist even without files. Uploading into a directory needs no\n" +
			"mkdir, but a directory that only its files imply is gone with the last of them, while\n" +
			"one made with mkdir stays until \"vela rmdir\" or \"vela rm -r\". Missing parents need not\n" +
			"be created first, and an existing directory is not an error. Anonymous visitors do not\n" +
			"see empty directories.",
		Args: minArgs(1), ValidArgsFunction: a.completeDirectories(),
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := folderPaths(args)
			if err != nil {
				return err
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, err := a.foldersClient(ctx)
			if err != nil {
				return err
			}
			errs := make([]error, len(paths))
			folders := []*api.Folder{}
			for i, p := range paths {
				f, created, err := c.CreateFolder(ctx, p)
				if err != nil {
					errs[i] = err
					continue
				}
				folders = append(folders, f)
				if created {
					a.printer.Printf("Created %s\n", p)
				} else {
					a.printer.Infof("%s exists already", p)
				}
			}
			if err := batchResult("create", len(paths), errs, paths); err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(folders)
			}
			return nil
		},
	}
}

func (a *App) rmdirCommand() *cobra.Command {
	return &cobra.Command{
		Use: "rmdir DIR...", Short: "Remove empty directories",
		Long: "Remove directories that hold neither files nor other directories. Several are removed in\n" +
			"the given order. Use \"vela rm -r\" to delete a directory with its contents.",
		Args: minArgs(1), ValidArgsFunction: a.completeDirectories(),
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := folderPaths(args)
			if err != nil {
				return err
			}
			ctx, cancel := a.ctx(cmd)
			defer cancel()
			c, err := a.foldersClient(ctx)
			if err != nil {
				return err
			}
			errs := make([]error, len(paths))
			for i, p := range paths {
				if errs[i] = c.RemoveFolder(ctx, p); errs[i] == nil {
					a.printer.Printf("Removed %s\n", p)
				}
				errs[i] = hintFor(errs[i], api.CodeDirNotEmpty, "use \"vela rm -r "+p+"\" to delete it with its contents")
			}
			if err := batchResult("remove", len(paths), errs, paths); err != nil {
				return err
			}
			if a.jsonOut {
				return a.printer.JSONValue(map[string][]string{"removed": paths})
			}
			return nil
		},
	}
}
