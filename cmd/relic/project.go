package main

import (
	"fmt"

	"github.com/docker/go-units"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func projectCmd(g *globals) *cobra.Command {
	return group("project", "Create, list, show, change and delete projects, and manage their members", "",
		projectCommands.createCmd(g),
		resourceListCmd(g, "project", nil),
		resourceGetCmd(g, "project", projectDetails),
		projectCommands.updateCmd(g),
		projectMemberAddCmd(g),
		projectMemberRemoveCmd(g),
		resourceDeleteCmd(g, "project", "Its members lose their roles. A project that still has repositories stays."),
	)
}

var projectCommands = resourceCommands[*relicv1.Project]{
	alias: "project",
	create: commandText{
		short: "Create a project",
		long: "Creates a project: members with roles, who share its repositories. The key is 2 to 32 lower-case letters " +
			"and digits, starting with a letter.",
		example: "  relic project create acme --name Acme --max-storage 100GiB\n" +
			"  relic project member-add acme alice --role admin\n" +
			"  relic repository create acme-libs --format maven --local --project acme",
	},
	update: commandText{
		short:   "Change a project",
		long:    "Changes the settings you name and keeps the others, and the members.",
		example: "  relic project update acme --max-storage 200GiB",
	},
	settings: func(s *settingFlags[*relicv1.Project]) {
		s.text("name", "the project's display name", func(p *relicv1.Project) *string {
			return &p.Name
		})
		s.text("description", "what the project is for", func(p *relicv1.Project) *string {
			return &p.Description
		})
		s.size(
			"max-storage",
			"the most the files of its repositories may take, such as 100GiB; 0 for no limit",
			func(p *relicv1.Project) *int64 {
				return &p.StorageQuotaBytes
			},
		)
	},
	blank: func(name string) *relicv1.Project {
		return &relicv1.Project{
			Key:  name,
			Name: name,
		}
	},
}

func projectDetails(m proto.Message) terminal.Table {
	p, _ := m.(*relicv1.Project)
	table := newSettingsTable()

	table.text("key", p.GetKey())
	table.text("name", p.GetName())
	table.text("description", p.GetDescription())

	members := make([]string, 0, len(p.GetMembers()))

	for _, member := range p.GetMembers() {
		name := member.GetName()
		if member.GetGroup() {
			name = "group " + name
		}

		members = append(members, name+" ("+enumText(member.GetRole().Descriptor(), member.GetRole().Number())+")")
	}

	table.list("members", members)
	table.list("repositories", p.GetRepositories())
	table.size("max storage", p.GetStorageQuotaBytes())
	table.text("used", units.BytesSize(float64(p.GetUsedBytes())))

	return table.Table
}

var projectRoleNames = map[string]relicv1.ProjectRole{
	"admin":     relicv1.ProjectRole_PROJECT_ROLE_ADMIN,
	"developer": relicv1.ProjectRole_PROJECT_ROLE_DEVELOPER,
	"viewer":    relicv1.ProjectRole_PROJECT_ROLE_VIEWER,
}

func projectMemberAddCmd(g *globals) *cobra.Command {
	var (
		role  string
		group bool
	)

	cmd := &cobra.Command{
		Use:     "member-add <project> <user-or-group>",
		Short:   "Add a member to a project, or change a member's role",
		Example: "  relic project member-add acme alice --role developer\n  relic project member-add acme qa --group --role viewer",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, ok := projectRoleNames[role]
			if !ok {
				return fmt.Errorf("unknown role %q: admin, developer or viewer", role)
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.projects.AddProjectMember(
				cmd.Context(),
				&relicv1.AddProjectMemberRequest{
					Key: args[0],
					Member: &relicv1.ProjectMember{
						Name:  args[1],
						Group: group,
						Role:  r,
					},
				},
			)
			if err != nil {
				return fmt.Errorf("add %s to %s: %w", args[1], args[0], err)
			}

			return printProjectMemberCount(cmd, res.GetProject())
		},
	}
	cmd.Flags().StringVar(&role, "role", "developer", "admin, developer or viewer")
	cmd.Flags().BoolVar(&group, "group", false, "the member is a group")
	_ = cmd.RegisterFlagCompletionFunc(
		"role",
		cobra.FixedCompletions(
			[]string{
				"admin",
				"developer",
				"viewer",
			},
			cobra.ShellCompDirectiveNoFileComp,
		),
	)

	return cmd
}

func projectMemberRemoveCmd(g *globals) *cobra.Command {
	var group bool

	cmd := &cobra.Command{
		Use:     "member-remove <project> <user-or-group>",
		Short:   "Remove a member from a project",
		Example: "  relic project member-remove acme alice",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.projects.RemoveProjectMember(
				cmd.Context(),
				&relicv1.RemoveProjectMemberRequest{
					Key:   args[0],
					Name:  args[1],
					Group: group,
				},
			)
			if err != nil {
				return fmt.Errorf("remove %s from %s: %w", args[1], args[0], err)
			}

			return printProjectMemberCount(cmd, res.GetProject())
		},
	}
	cmd.Flags().BoolVar(&group, "group", false, "the member is a group")

	return cmd
}

func printProjectMemberCount(cmd *cobra.Command, p *relicv1.Project) error {
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s has %d members\n", p.GetKey(), len(p.GetMembers()))

	return err
}
