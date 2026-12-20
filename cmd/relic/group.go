package main

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func groupCmd(g *globals) *cobra.Command {
	return group("group", "Create, list, show, change and delete groups of users", "",
		groupCommands.createCmd(g),
		resourceListCmd(g, "group", nil),
		resourceGetCmd(g, "group", groupDetails),
		groupCommands.updateCmd(g),
		groupMemberAddCmd(g),
		groupMemberRemoveCmd(g),
		resourceDeleteCmd(g, "group", "Its members stay, and lose what the group's permissions and projects allow."),
	)
}

var groupCommands = resourceCommands[*relicv1.Group]{
	alias: "group",
	create: commandText{
		short: "Create a group",
		example: "  relic group create developers\n" +
			"  relic group create developers --description 'Everyone who builds' --members alice,bob",
	},
	update: commandText{
		short: "Change a group",
		long: "Changes the settings you name and keeps the others. --members replaces all the members; member-add and " +
			"member-remove change some of them.",
		example: "  relic group update developers --description 'Everyone who builds'\n" +
			"  relic group update developers --viewer",
	},
	settings: func(s *settingFlags[*relicv1.Group]) {
		s.text("description", "what the group is for", func(gr *relicv1.Group) *string {
			return &gr.Description
		})
		s.list("members", "the users in the group", func(gr *relicv1.Group) *[]string {
			return &gr.Members
		})
		s.flag("admin", "let the members do everything", func(gr *relicv1.Group) *bool {
			return &gr.Admin
		})
		s.flag(
			"viewer",
			"let the members see the administration pages without changing anything",
			func(gr *relicv1.Group) *bool {
				return &gr.Viewer
			},
		)
		s.flag("default-for-new-users", "add users created without groups to the group", func(gr *relicv1.Group) *bool {
			return &gr.DefaultForNewUsers
		})
	},
	blank: func(name string) *relicv1.Group {
		return &relicv1.Group{
			Name: name,
		}
	},
}

func groupMemberAddCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:     "member-add <group> <user>...",
		Short:   "Add users to a group",
		Example: "  relic group member-add developers alice bob",
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeResource(cmd, g, "group", args[0], func(c *client, gr *relicv1.Group) error {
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
			return changeResource(cmd, g, "group", args[0], func(_ *client, gr *relicv1.Group) error {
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

func groupDetails(m proto.Message) terminal.Table {
	gr, _ := m.(*relicv1.Group)
	table := newSettingsTable()

	table.text("name", gr.GetName())
	table.text("description", gr.GetDescription())
	table.list("members", gr.GetMembers())
	table.flag("admin", gr.GetAdmin())
	table.flag("viewer", gr.GetViewer())
	table.flag("default for new users", gr.GetDefaultForNewUsers())

	return table.Table
}
