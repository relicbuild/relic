package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func userCmd(g *globals) *cobra.Command {
	return group(
		"user",
		"Create, list, show, change and delete users",
		"",
		userCommands.createCmd(g),
		resourceListCmd(g, "user", nil),
		resourceGetCmd(g, "user", userDetails),
		userCommands.updateCmd(g),
		userPasswordCmd(g),
		resourceDeleteCmd(
			g,
			"user",
			"Their tokens stop working, and they lose their groups, permissions and projects.",
		),
	)
}

var userCommands = resourceCommands[*relicv1.User]{
	alias: "user",
	create: commandText{
		short: "Create a user",
		long: "Creates a user who signs in with a password of at least 8 characters. On a terminal it asks for the " +
			"password; --password-stdin reads it from standard input.\n" +
			"A new user sees nothing until a permission, a group or a project gives access.",
		example: "  relic user create alice --email alice@example.com\n" +
			"  relic user create alice --groups developers\n" +
			"  printf '%s\\n' \"$PASSWORD\" | relic user create ci --password-stdin",
	},
	update: commandText{
		short: "Change a user",
		long: "Changes the settings you name and keeps the others. --groups replaces all the user's groups; an empty " +
			"value removes the user from every group. relic group member-add and member-remove change one group.",
		example: "  relic user update alice --email alice@example.com\n" +
			"  relic user update alice --admin=false\n" +
			"  relic user update alice --disabled",
	},
	settings: func(s *settingFlags[*relicv1.User]) {
		s.text("email", "the user's email address", func(u *relicv1.User) *string {
			return &u.Email
		})
		s.list("groups", "the groups the user is in", func(u *relicv1.User) *[]string {
			return &u.Groups
		})
		s.flag("admin", "let the user do everything", func(u *relicv1.User) *bool {
			return &u.Admin
		})
		s.flag(
			"viewer",
			"let the user see the administration pages without changing anything",
			func(u *relicv1.User) *bool {
				return &u.Viewer
			},
		)
		s.flag("disabled", "stop the user from signing in and their tokens from working", func(u *relicv1.User) *bool {
			return &u.Disabled
		})
	},
	blank: func(name string) *relicv1.User {
		return &relicv1.User{
			Name: name,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.User) error {
		fromStdin := cmd.Flags().Bool("password-stdin", false, "read the password from standard input")

		return func(u *relicv1.User) (err error) {
			u.Password, err = readNewPassword(cmd, *fromStdin)

			return err
		}
	},
	next: func(cmd *cobra.Command, c *client, u *relicv1.User) error {
		saved, err := getResource[*relicv1.User](cmd.Context(), c, "user", u.GetName())
		if err != nil || saved.GetAdmin() || len(saved.GetGroups()) > 0 {
			return err
		}

		_, err = fmt.Fprintf(
			cmd.OutOrStdout(),
			"\n%[1]s sees no repositories yet. Give access:\n"+
				"  relic permission create <name> --repositories <repository> --users %[1]s --actions read\n",
			u.GetName(),
		)

		return err
	},
}

func userPasswordCmd(g *globals) *cobra.Command {
	var passwordStdin bool

	cmd := &cobra.Command{
		Use:   "password <name>",
		Short: "Set a new password for a user",
		Long: "Sets a new password for a user, without the current one. Their tokens and sessions stay valid. Users of " +
			"LDAP or single sign-on change their password there. relic auth password changes your own.",
		Example: "  relic user password alice\n" +
			"  printf '%s\\n' \"$PASSWORD\" | relic user password ci --password-stdin",
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			u, err := getResource[*relicv1.User](cmd.Context(), c, "user", args[0])
			if err != nil {
				return err
			}

			if realm := u.GetRealm(); realm != relicv1.Realm_REALM_INTERNAL {
				return fmt.Errorf(
					"%s signs in with %s, which keeps the password",
					args[0],
					strings.ToUpper(enumText(realm.Descriptor(), realm.Number())),
				)
			}

			password, err := readNewPassword(cmd, passwordStdin)
			if err != nil {
				return err
			}

			if err := changeItem(cmd.Context(), c, "user", args[0], func(u *relicv1.User) error {
				u.Password = password

				return nil
			}); err != nil {
				return fmt.Errorf("set the password of %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Changed the password of %s\n", args[0])

			return err
		},
	}
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the new password from standard input")

	return cmd
}

func readNewPassword(cmd *cobra.Command, fromStdin bool) (string, error) {
	if fromStdin {
		return readPassword(cmd, true)
	}

	answers, err := askPasswords(cmd, "New password: ", "New password again: ")
	if err != nil {
		return "", err
	}

	if answers[0] != answers[1] {
		return "", errors.New("the passwords differ")
	}

	return answers[0], nil
}

func userDetails(m proto.Message) terminal.Table {
	u, _ := m.(*relicv1.User)
	table := newSettingsTable()

	table.text("name", u.GetName())
	table.text("email", u.GetEmail())
	table.list("groups", u.GetGroups())
	table.flag("admin", u.GetAdmin())
	table.flag("viewer", u.GetViewer())
	table.flag("disabled", u.GetDisabled())
	table.text("signs in with", enumText(u.GetRealm().Descriptor(), u.GetRealm().Number()))

	return table.Table
}
