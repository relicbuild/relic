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
		userCreateCmd(g),
		resourceListCmd(g, "user", nil),
		resourceGetCmd(g, "user", userDetails),
		userUpdateCmd(g),
		userPasswordCmd(g),
		resourceDeleteCmd(
			g,
			"user",
			"Their tokens stop working, and they lose their groups, permissions and projects.",
		),
	)
}

type userSettings struct {
	email                   string
	groups                  []string
	admin, viewer, disabled bool
}

func (s *userSettings) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&s.email, "email", "", "the user's email address")
	f.StringSliceVar(&s.groups, "groups", nil, "the groups the user is in")
	f.BoolVar(&s.admin, "admin", false, "let the user do everything")
	f.BoolVar(&s.viewer, "viewer", false, "let the user see the administration pages without changing anything")
}

func (s *userSettings) apply(cmd *cobra.Command, u *relicv1.User) {
	f := cmd.Flags()

	if f.Changed("email") {
		u.Email = s.email
	}

	if f.Changed("groups") {
		u.Groups = s.groups
	}

	if f.Changed("admin") {
		u.Admin = s.admin
	}

	if f.Changed("viewer") {
		u.Viewer = s.viewer
	}

	if f.Changed("disabled") {
		u.Disabled = s.disabled
	}
}

func userCreateCmd(g *globals) *cobra.Command {
	var passwordStdin bool

	settings := userSettings{}

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a user",
		Long: "Creates a user who signs in with a password of at least 8 characters. On a terminal it asks for the " +
			"password; --password-stdin reads it from standard input.\n" +
			"A new user sees nothing until a permission, a group or a project gives access.",
		Example: "  relic user create alice --email alice@example.com\n" +
			"  relic user create alice --groups developers\n" +
			"  printf '%s\\n' \"$PASSWORD\" | relic user create ci --password-stdin",
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := checkNameFree(cmd.Context(), c, "user", args[0]); err != nil {
				return err
			}

			u := &relicv1.User{
				Name: args[0],
			}
			settings.apply(cmd, u)

			if u.Password, err = readNewPassword(cmd, passwordStdin); err != nil {
				return err
			}

			res, err := c.security.PutUser(cmd.Context(), &relicv1.PutUserRequest{
				User: u,
			})
			if err != nil {
				return fmt.Errorf("create %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n", args[0])
			if err != nil || res.GetUser().GetAdmin() || len(res.GetUser().GetGroups()) > 0 {
				return err
			}

			_, err = fmt.Fprintf(
				cmd.OutOrStdout(),
				"\n%[1]s sees no repositories yet. Give access:\n"+
					"  relic permission create <name> --repositories <repository> --users %[1]s --actions read\n",
				args[0],
			)

			return err
		},
	}
	settings.register(cmd)
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the password from standard input")

	return cmd
}

func userUpdateCmd(g *globals) *cobra.Command {
	settings := userSettings{}

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Change a user",
		Long: "Changes the settings you name and keeps the others. --groups replaces all the user's groups; an empty " +
			"value removes the user from every group. relic group member-add and member-remove change one group.",
		Example: "  relic user update alice --email alice@example.com\n" +
			"  relic user update alice --admin=false\n" +
			"  relic user update alice --disabled",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anyFlagGiven(cmd, "email", "groups", "admin", "viewer", "disabled") {
				return errors.New("nothing to change: name at least one setting, such as --email")
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			u, err := getResource[*relicv1.User](cmd.Context(), c, "user", args[0])
			if err != nil {
				return err
			}

			settings.apply(cmd, u)

			if err := updateUser(cmd.Context(), c, u); err != nil {
				return fmt.Errorf("update %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Updated %s\n", args[0])

			return err
		},
	}
	settings.register(cmd)
	cmd.Flags().BoolVar(
		&settings.disabled,
		"disabled",
		false,
		"stop the user from signing in and their tokens from working",
	)

	return cmd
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

			if u.Password, err = readNewPassword(cmd, passwordStdin); err != nil {
				return err
			}

			if err := updateUser(cmd.Context(), c, u); err != nil {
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
	table.text("groups", strings.Join(u.GetGroups(), ", "))
	table.flag("admin", u.GetAdmin())
	table.flag("viewer", u.GetViewer())
	table.flag("disabled", u.GetDisabled())
	table.text("signs in with", enumText(u.GetRealm().Descriptor(), u.GetRealm().Number()))

	return table.Table
}
