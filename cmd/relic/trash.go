package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func trashCmd(g *globals) *cobra.Command {
	return group("trash", "List, restore and delete what was deleted from repositories", "",
		trashListCmd(g),
		trashRestoreCmd(g),
		deleteNamedCmd(g, deletion{
			command:     "trash",
			argument:    "path",
			singular:    "trash entry",
			plural:      "trash entries",
			consequence: "They cannot be restored.",
			example:     "libs/org/app/1.0/app-1.0.jar",
			find:        findTrashEntry,
			delete: func(ctx context.Context, c *client, path string) error {
				_, err := c.trash.DeleteTrashEntry(ctx, &relicv1.DeleteTrashEntryRequest{
					Path: path,
				})

				return err
			},
		}),
		trashEmptyCmd(g),
	)
}

func findTrashEntry(ctx context.Context, c *client, path string) error {
	path = strings.Trim(path, "/")

	for page := int32(1); ; page++ {
		res, err := c.trash.ListTrash(ctx, &relicv1.ListTrashRequest{
			Page:     page,
			PageSize: 200,
		})
		if err != nil {
			return err
		}

		for _, entry := range res.GetEntries() {
			if entry.GetPath() == path {
				return nil
			}

			if strings.HasPrefix(path, entry.GetPath()+"/") {
				return findInTrashedFolder(ctx, c, res.GetRepository(), path)
			}
		}

		if len(res.GetEntries()) == 0 || int64(page)*200 >= res.GetTotal() {
			return connect.Errorf(connect.CodeNotFound, "%s is not in the trash", path)
		}
	}
}

// findInTrashedFolder looks for path in the repository that holds the trash, which older servers do not name.
func findInTrashedFolder(ctx context.Context, c *client, repository, path string) error {
	if repository == "" {
		return nil
	}

	_, err := c.artifacts.StatItem(ctx, &relicv1.StatItemRequest{
		Repository: repository,
		Path:       path,
	})

	return err
}

func trashListCmd(g *globals) *cobra.Command {
	var (
		request relicv1.ListTrashRequest
		output  string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List what is in the trash, newest first",
		Example: "  relic trash list\n  relic trash list --repository libs --deleted-by alice\n" +
			"  relic trash list --query app-1.0 -o json",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if request.GetPage() < 1 || request.GetPageSize() < 1 || request.GetPageSize() > 200 {
				return fmt.Errorf(
					"--page %d --page-size %d: pages count from 1 and hold 1 to 200 entries",
					request.GetPage(),
					request.GetPageSize(),
				)
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.trash.ListTrash(cmd.Context(), &request)
			if err != nil {
				return fmt.Errorf("list the trash: %w", err)
			}

			if err := printMessage(cmd.OutOrStdout(), output, res, func(w io.Writer) error {
				return printTrash(w, res.GetEntries())
			}); err != nil {
				return err
			}

			shown := int64(request.GetPage()-1)*int64(request.GetPageSize()) + int64(len(res.GetEntries()))
			if shown < res.GetTotal() {
				_, err = fmt.Fprintf(
					cmd.ErrOrStderr(),
					"%d of %d entries; --page %d lists more\n",
					shown,
					res.GetTotal(),
					request.GetPage()+1,
				)
			}

			return err
		},
	}
	cmd.Flags().StringVar(&request.OriginalRepository, "repository", "", "only what was deleted from this repository")
	cmd.Flags().StringVar(&request.DeletedBy, "deleted-by", "", "only what this user deleted")
	cmd.Flags().StringVar(&request.Query, "query", "", "only entries with this in their path or in the user's name")
	cmd.Flags().Int32Var(&request.Page, "page", 1, "the page to list, counting from 1")
	cmd.Flags().Int32Var(&request.PageSize, "page-size", 50, "entries per page, at most 200")
	outputFlag(cmd, &output)

	return cmd
}

func printTrash(w io.Writer, entries []*relicv1.TrashEntry) error {
	table := terminal.Table{
		Headers: []string{
			"PATH",
			"SIZE",
			"DELETED",
			"BY",
		},
		RightAligned: []int{
			1,
		},
	}

	for _, entry := range entries {
		path, size := entry.GetPath(), terminal.ByteSize(entry.GetSize())
		if entry.GetFolder() {
			path, size = path+"/", ""
		}

		table.Rows = append(table.Rows, []string{
			path,
			size,
			localTime(entry.GetDeleted(), time.DateTime),
			entry.GetDeletedBy(),
		})
	}

	return table.Print(w)
}

func trashRestoreCmd(g *globals) *cobra.Command {
	var to string

	cmd := &cobra.Command{
		Use:   "restore <path>",
		Short: "Put a file or folder back",
		Long: "Puts a file or folder from the trash back where it was, or in another place with --to. <path> is the " +
			"one relic trash list shows.",
		Example: "  relic trash restore libs/org/app/1.0/app-1.0.jar\n" +
			"  relic trash restore libs/org/app/1.0/app-1.0.jar --to libs-old/org/app/1.0/app-1.0.jar",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			repository, path, _ := strings.Cut(to, "/")
			if to != "" && (repository == "" || path == "") {
				return fmt.Errorf("--to %q: write it as <repository>/<path>", to)
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if _, err := c.trash.RestoreTrash(cmd.Context(), &relicv1.RestoreTrashRequest{
				Path:         strings.TrimSuffix(args[0], "/"),
				ToRepository: repository,
				ToPath:       path,
			}); err != nil {
				return fmt.Errorf("restore %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Restored %s\n", args[0])

			return err
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "put it at this <repository>/<path> instead of where it was")

	return cmd
}

func trashEmptyCmd(g *globals) *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:     "empty",
		Short:   "Delete everything in the trash",
		Long:    "Deletes everything in the trash for good. It asks first (--yes does not).",
		Example: "  relic trash empty\n  relic trash empty --yes",
		Args:    cobra.NoArgs,
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.trash.ListTrash(cmd.Context(), &relicv1.ListTrashRequest{
				PageSize: 1,
			})
			if err != nil {
				return fmt.Errorf("list the trash: %w", err)
			}

			if res.GetTotal() == 0 {
				return errors.New("the trash is empty")
			}

			if !yes {
				question := fmt.Sprintf("This deletes all %d entries for good. Delete? [y/N] ", res.GetTotal())
				if ok, err := confirmed(cmd, question); err != nil || !ok {
					return err
				}
			}

			if _, err := c.trash.EmptyTrash(cmd.Context(), &relicv1.EmptyTrashRequest{}); err != nil {
				return fmt.Errorf("empty the trash: %w", err)
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), "Emptied the trash")

			return err
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before deleting")

	return cmd
}
