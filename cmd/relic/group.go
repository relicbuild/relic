package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func groupCmd(g *globals) *cobra.Command {
	return group("group", "Create, list, show, change and delete groups of users", "",
		groupCreateCmd(g),
		resourceListCmd(g, "group", nil),
		resourceGetCmd(g, "group", groupDetails),
		groupUpdateCmd(g),
		groupMemberAddCmd(g),
		groupMemberRemoveCmd(g),
		resourceDeleteCmd(g, "group", "Its members stay, and lose what the group's permissions and projects allow."),
	)
}

type groupSettings struct {
	description                       string
	members                           []string
	admin, viewer, defaultForNewUsers bool
}

var groupSettingNames = []string{
	"description",
	"members",
	"admin",
	"viewer",
	"default-for-new-users",
}

func (s *groupSettings) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&s.description, "description", "", "what the group is for")
	f.StringSliceVar(&s.members, "members", nil, "the users in the group")
	f.BoolVar(&s.admin, "admin", false, "let the members do everything")
	f.BoolVar(&s.viewer, "viewer", false, "let the members see the administration pages without changing anything")
	f.BoolVar(&s.defaultForNewUsers, "default-for-new-users", false, "add users created without groups to the group")
}

func (s *groupSettings) apply(cmd *cobra.Command, gr *relicv1.Group) {
	f := cmd.Flags()

	if f.Changed("description") {
		gr.Description = s.description
	}

	if f.Changed("members") {
		gr.Members = s.members
	}

	if f.Changed("admin") {
		gr.Admin = s.admin
	}

	if f.Changed("viewer") {
		gr.Viewer = s.viewer
	}

	if f.Changed("default-for-new-users") {
		gr.DefaultForNewUsers = s.defaultForNewUsers
	}
}

func groupCreateCmd(g *globals) *cobra.Command {
	settings := groupSettings{}

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a group",
		Example: "  relic group create developers\n" +
			"  relic group create developers --description 'Everyone who builds' --members alice,bob",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := checkNameFree(cmd.Context(), c, "group", args[0]); err != nil {
				return err
			}

			gr := &relicv1.Group{
				Name: args[0],
			}
			settings.apply(cmd, gr)

			if err := putGroup(cmd.Context(), c, gr); err != nil {
				return fmt.Errorf("create %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n", args[0])

			return err
		},
	}
	settings.register(cmd)

	return cmd
}

func groupUpdateCmd(g *globals) *cobra.Command {
	settings := groupSettings{}

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Change a group",
		Long: "Changes the settings you name and keeps the others. --members replaces all the members; member-add and " +
			"member-remove change some of them.",
		Example: "  relic group update developers --description 'Everyone who builds'\n" +
			"  relic group update developers --viewer",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anyFlagGiven(cmd, groupSettingNames...) {
				return errors.New("nothing to change: name at least one setting, such as --description")
			}

			return changeGroup(cmd, g, args[0], func(_ *client, gr *relicv1.Group) error {
				settings.apply(cmd, gr)

				return nil
			})
		},
	}
	settings.register(cmd)

	return cmd
}

func groupMemberAddCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "member-add <group> <user>...",
		Short:   "Add users to a group",
		Example: "  relic group member-add developers alice bob",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeGroup(cmd, g, args[0], func(c *client, gr *relicv1.Group) error {
				for _, name := range args[1:] {
					if _, err := getResource[*relicv1.User](cmd.Context(), c, "user", name); err != nil {
						return err
					}

					if !slices.Contains(gr.GetMembers(), name) {
						gr.Members = append(gr.Members, name)
					}
				}

				return nil
			})
		},
	}
}

func groupMemberRemoveCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "member-remove <group> <user>...",
		Short:   "Remove users from a group",
		Example: "  relic group member-remove developers alice",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeGroup(cmd, g, args[0], func(_ *client, gr *relicv1.Group) error {
				for _, name := range args[1:] {
					i := slices.Index(gr.GetMembers(), name)
					if i < 0 {
						return fmt.Errorf("%s is not in %s", name, args[0])
					}

					gr.Members = slices.Delete(gr.GetMembers(), i, i+1)
				}

				return nil
			})
		},
	}
}

func changeGroup(cmd *cobra.Command, g *globals, name string, change func(*client, *relicv1.Group) error) error {
	c, err := g.dial()
	if err != nil {
		return err
	}

	gr, err := getResource[*relicv1.Group](cmd.Context(), c, "group", name)
	if err != nil {
		return err
	}

	if err := change(c, gr); err != nil {
		return err
	}

	if err := putGroup(cmd.Context(), c, gr); err != nil {
		return fmt.Errorf("update %s: %w", name, err)
	}

	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Updated %s\n", name)

	return err
}

func groupDetails(m proto.Message) terminal.Table {
	gr, _ := m.(*relicv1.Group)
	table := newSettingsTable()

	table.text("name", gr.GetName())
	table.text("description", gr.GetDescription())
	table.text("members", strings.Join(gr.GetMembers(), ", "))
	table.flag("admin", gr.GetAdmin())
	table.flag("viewer", gr.GetViewer())
	table.flag("default for new users", gr.GetDefaultForNewUsers())

	return table.Table
}
