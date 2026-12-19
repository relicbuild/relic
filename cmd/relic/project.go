package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/docker/go-units"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func projectCmd(g *globals) *cobra.Command {
	return group("project", "Create, list, show, change and delete projects, and manage their members", "",
		projectCreateCmd(g),
		resourceListCmd(g, "project", nil),
		resourceGetCmd(g, "project", projectDetails),
		projectUpdateCmd(g),
		projectMemberAddCmd(g),
		projectMemberRemoveCmd(g),
		resourceDeleteCmd(g, "project", "Its members lose their roles. A project that still has repositories stays."),
	)
}

type projectSettings struct {
	name, description, maxStorage string
}

func (s *projectSettings) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&s.name, "name", "", "the project's display name")
	f.StringVar(&s.description, "description", "", "what the project is for")
	f.StringVar(
		&s.maxStorage,
		"max-storage",
		"",
		"the most the files of its repositories may take, such as 100GiB; 0 for no limit",
	)
}

func (s *projectSettings) apply(cmd *cobra.Command, p *relicv1.Project) error {
	f := cmd.Flags()

	if f.Changed("name") {
		p.Name = s.name
	}

	if f.Changed("description") {
		p.Description = s.description
	}

	if f.Changed("max-storage") {
		size, err := parseSize(s.maxStorage)
		if err != nil {
			return fmt.Errorf("--max-storage: %w", err)
		}

		p.StorageQuotaBytes = size
	}

	return nil
}

func projectCreateCmd(g *globals) *cobra.Command {
	settings := projectSettings{}

	cmd := &cobra.Command{
		Use:   "create <key>",
		Short: "Create a project",
		Long: "Creates a project: members with roles, who share its repositories. The key is 2 to 32 lower-case letters " +
			"and digits, starting with a letter.",
		Example: "  relic project create acme --name Acme --max-storage 100GiB\n" +
			"  relic project member-add acme alice --role admin\n" +
			"  relic repository create acme-libs --format maven --local --project acme",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p := &relicv1.Project{
				Key:  args[0],
				Name: args[0],
			}
			if err := settings.apply(cmd, p); err != nil {
				return err
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := checkNameFree(cmd.Context(), c, "project", args[0]); err != nil {
				return err
			}

			if err := putProject(cmd.Context(), c, p); err != nil {
				return fmt.Errorf("create %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n", args[0])

			return err
		},
	}
	settings.register(cmd)

	return cmd
}

func projectUpdateCmd(g *globals) *cobra.Command {
	settings := projectSettings{}

	cmd := &cobra.Command{
		Use:     "update <key>",
		Short:   "Change a project",
		Long:    "Changes the settings you name and keeps the others, and the members.",
		Example: "  relic project update acme --max-storage 200GiB",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !anyFlagGiven(cmd, "name", "description", "max-storage") {
				return errors.New("nothing to change: name at least one setting, such as --max-storage")
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			p, err := getResource[*relicv1.Project](cmd.Context(), c, "project", args[0])
			if err != nil {
				return err
			}

			if err := settings.apply(cmd, p); err != nil {
				return err
			}

			if err := putProject(cmd.Context(), c, p); err != nil {
				return fmt.Errorf("update %s: %w", args[0], err)
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Updated %s\n", args[0])

			return err
		},
	}
	settings.register(cmd)

	return cmd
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

	table.text("members", strings.Join(members, ", "))
	table.text("repositories", strings.Join(p.GetRepositories(), ", "))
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
