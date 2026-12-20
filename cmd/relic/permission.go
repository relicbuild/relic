package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func permissionCmd(g *globals) *cobra.Command {
	return group("permission", "Decide what users and groups may do in which repositories", "",
		permissionCreateCmd(g),
		resourceListCmd(g, "permission", permissionTable),
		resourceGetCmd(g, "permission", func(m proto.Message) terminal.Table {
			return permissionTable([]proto.Message{
				m,
			})
		}),
		permissionUpdateCmd(g),
		permissionGrantCmd(g),
		permissionRevokeCmd(g),
		resourceDeleteCmd(g, "permission", "Users and groups lose the access it gives."),
	)
}

// permissionScope is what a rule covers.
type permissionScope struct {
	resource                             string
	repositories, sets, include, exclude []string
}

var permissionScopeNames = []string{
	"repositories",
	"sets",
	"include",
	"exclude",
}

func (s *permissionScope) register(cmd *cobra.Command) {
	resourceFlag(cmd, &s.resource, "repository")

	f := cmd.Flags()
	f.StringSliceVar(&s.repositories, "repositories", nil, "the repositories it covers, by name")
	f.StringSliceVar(&s.sets, "sets", nil, "cover all, all local or all remote repositories: all, local, remote")
	f.StringSliceVar(&s.include, "include", nil, "cover only these paths, such as com/acme/** (default all)")
	f.StringSliceVar(&s.exclude, "exclude", nil, "leave these paths out")
	completeEnum(cmd, "sets", relicv1.RepositorySet(0).Descriptor())
}

func (s *permissionScope) apply(cmd *cobra.Command, c *client, rule *relicv1.PermissionRule) error {
	f := cmd.Flags()

	if rule.GetSelector() == nil || f.Changed("repositories") || f.Changed("sets") {
		rule.Selector = &relicv1.RepositorySelector{}
	}

	if f.Changed("repositories") {
		for _, name := range s.repositories {
			if _, err := getResource[*relicv1.Repository](cmd.Context(), c, "repository", name); err != nil {
				return err
			}
		}

		rule.Selector.Repositories = s.repositories
	}

	if f.Changed("sets") {
		sets, err := parseEnums("sets", s.sets, func(n protoreflect.EnumNumber) relicv1.RepositorySet {
			return relicv1.RepositorySet(n)
		})
		if err != nil {
			return err
		}

		rule.Selector.Sets = sets
	}

	if f.Changed("include") {
		rule.Include = s.include
	}

	if f.Changed("exclude") {
		rule.Exclude = s.exclude
	}

	if len(rule.GetSelector().GetRepositories())+len(rule.GetSelector().GetSets()) > 0 {
		return nil
	}

	if rule.GetResource() == relicv1.ResourceKind_RESOURCE_KIND_REPOSITORY {
		return errors.New("say which repositories with --repositories or --sets, such as --sets all")
	}

	rule.Selector.Sets = []relicv1.RepositorySet{
		relicv1.RepositorySet_REPOSITORY_SET_ALL,
	}

	return nil
}

func resourceFlag(cmd *cobra.Command, resource *string, value string) {
	cmd.Flags().StringVar(resource, "resource", value, "what the rule is about: repository, build or release")
	completeEnum(cmd, "resource", relicv1.ResourceKind(0).Descriptor())
}

func completeEnum(cmd *cobra.Command, flag string, ed protoreflect.EnumDescriptor) {
	_ = cmd.RegisterFlagCompletionFunc(
		flag,
		cobra.FixedCompletions(enumNames(ed), cobra.ShellCompDirectiveNoFileComp),
	)
}

func parseResource(s string) (relicv1.ResourceKind, error) {
	resources, err := parseEnums("resource", []string{
		s,
	}, func(n protoreflect.EnumNumber) relicv1.ResourceKind {
		return relicv1.ResourceKind(n)
	})
	if err != nil {
		return 0, err
	}

	return resources[0], nil
}

type grantees struct {
	users, groups, actions []string
}

func (s *grantees) register(cmd *cobra.Command, defaultActions []string, actionsUsage string) {
	f := cmd.Flags()
	f.StringSliceVar(&s.users, "users", nil, "the users")
	f.StringSliceVar(&s.groups, "groups", nil, "the groups")
	f.StringSliceVar(&s.actions, "actions", defaultActions, actionsUsage)
	cmd.MarkFlagsOneRequired("users", "groups")
	completeEnum(cmd, "actions", relicv1.Action(0).Descriptor())
}

func (s *grantees) parseActions() ([]relicv1.Action, error) {
	return parseEnums("actions", s.actions, func(n protoreflect.EnumNumber) relicv1.Action {
		return relicv1.Action(n)
	})
}

func (s *grantees) grants() []*relicv1.PermissionGrant {
	grants := make([]*relicv1.PermissionGrant, 0, len(s.users)+len(s.groups))

	for _, name := range s.users {
		grants = append(grants, &relicv1.PermissionGrant{
			Principal: &relicv1.PermissionGrant_User{
				User: name,
			},
		})
	}

	for _, name := range s.groups {
		grants = append(grants, &relicv1.PermissionGrant{
			Principal: &relicv1.PermissionGrant_Group{
				Group: name,
			},
		})
	}

	return grants
}

func samePrincipal(a, b *relicv1.PermissionGrant) bool {
	return a.GetUser() == b.GetUser() && a.GetGroup() == b.GetGroup()
}

func principalText(grant *relicv1.PermissionGrant) string {
	if grant.GetGroup() != "" {
		return "group " + grant.GetGroup()
	}

	return grant.GetUser()
}

func (s *grantees) grant(rule *relicv1.PermissionRule) error {
	actions, err := s.parseActions()
	if err != nil {
		return err
	}

	if len(actions) == 0 {
		return errors.New("--actions names no action")
	}

	for _, wanted := range s.grants() {
		i := slices.IndexFunc(rule.GetGrants(), func(existing *relicv1.PermissionGrant) bool {
			return samePrincipal(existing, wanted)
		})
		if i < 0 {
			rule.Grants = append(rule.Grants, wanted)
			i = len(rule.GetGrants()) - 1
		}

		for _, action := range actions {
			if !slices.Contains(rule.GetGrants()[i].GetActions(), action) {
				rule.Grants[i].Actions = append(rule.Grants[i].Actions, action)
			}
		}
	}

	return nil
}

// revoke takes the actions, or without any all of them, from the users and groups in rules.
func (s *grantees) revoke(name string, rules []*relicv1.PermissionRule) error {
	actions, err := s.parseActions()
	if err != nil {
		return err
	}

	for _, unwanted := range s.grants() {
		changed := false

		for _, rule := range rules {
			for _, grant := range rule.GetGrants() {
				if !samePrincipal(grant, unwanted) {
					continue
				}

				kept := slices.DeleteFunc(slices.Clone(grant.GetActions()), func(a relicv1.Action) bool {
					return len(actions) == 0 || slices.Contains(actions, a)
				})
				changed = changed || len(actions) == 0 || len(kept) < len(grant.GetActions())
				grant.Actions = kept
			}

			rule.Grants = slices.DeleteFunc(rule.GetGrants(), func(grant *relicv1.PermissionGrant) bool {
				return samePrincipal(grant, unwanted) && len(grant.GetActions()) == 0
			})
		}

		if !changed {
			return fmt.Errorf("%s gives %s nothing to revoke", name, principalText(unwanted))
		}
	}

	return nil
}

func permissionCreateCmd(g *globals) *cobra.Command {
	scope, to := permissionScope{}, grantees{}

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Give users and groups access to repositories",
		Long: "Creates a permission: who may do what in which repositories. The actions are read, write, annotate, " +
			"delete, promote and manage (all of them); write does not include read.\n" +
			"relic permission grant gives more users and groups access, also with other actions. With --resource " +
			"build or release the rule is about published builds or release versions, in all repositories unless you " +
			"name some.",
		Example: "  relic permission create npm-users --repositories npm,npm-local,npm-remote --users alice " +
			"--actions read,write\n" +
			"  relic permission create readers --sets all --groups developers\n" +
			"  relic permission create app-builds --resource build --include 'my-app/**' --groups developers",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resource, err := parseResource(scope.resource)
			if err != nil {
				return err
			}

			rule := &relicv1.PermissionRule{
				Resource: resource,
			}
			if err := to.grant(rule); err != nil {
				return err
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := checkNameFree(cmd.Context(), c, "permission", args[0]); err != nil {
				return err
			}

			if err := scope.apply(cmd, c, rule); err != nil {
				return err
			}

			if err := mustKind("permission").create(cmd.Context(), c, &relicv1.Permission{
				Name: args[0],
				Rules: []*relicv1.PermissionRule{
					rule,
				},
			}); err != nil {
				return fmt.Errorf("create %s: %w", args[0], err)
			}

			return printPermission(cmd, c, args[0])
		},
	}
	scope.register(cmd)
	to.register(cmd, []string{
		"read",
	}, "what they may do: read, write, annotate, delete, promote, manage")

	return cmd
}

func permissionUpdateCmd(g *globals) *cobra.Command {
	scope := permissionScope{}

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Change which repositories and paths a permission covers",
		Long: "Changes what a permission covers, for everyone in it. --repositories and --sets replace all it covered; " +
			"--include and --exclude replace their own list. What you do not name stays. A permission has one rule " +
			"for each --resource; update adds the one it lacks.\n" +
			"relic permission grant and revoke change who has access.",
		Example: "  relic permission update npm-users --repositories npm,npm-local\n" +
			"  relic permission update libs --include 'com/acme/**'",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resource, err := parseResource(scope.resource)
			if err != nil {
				return err
			}

			if !anyFlagGiven(cmd, permissionScopeNames...) {
				return errors.New("nothing to change: name at least one setting, such as --repositories")
			}

			return changePermission(cmd, g, args[0], func(c *client, p *relicv1.Permission) error {
				rule := permissionRule(p, resource)
				if rule == nil {
					rule = &relicv1.PermissionRule{
						Resource: resource,
					}
					p.Rules = append(p.Rules, rule)
				}

				return scope.apply(cmd, c, rule)
			})
		},
	}
	scope.register(cmd)

	return cmd
}

func permissionGrantCmd(g *globals) *cobra.Command {
	var resource string

	to := grantees{}

	cmd := &cobra.Command{
		Use:   "grant <name>",
		Short: "Give more users and groups access through a permission",
		Long: "Adds users and groups to a permission, or adds actions to the ones they have. Nobody loses access.\n" +
			"relic permission create makes a new permission.",
		Example: "  relic permission grant npm-users --users bob --actions read\n" +
			"  relic permission grant npm-users --groups developers --actions read,write",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind, err := parseResource(resource)
			if err != nil {
				return err
			}

			return changePermission(cmd, g, args[0], func(_ *client, p *relicv1.Permission) error {
				rule := permissionRule(p, kind)
				if rule == nil {
					return fmt.Errorf(
						"%[1]s has no %[2]s rule: add one with relic permission update %[1]s --resource %[2]s",
						args[0],
						enumText(kind.Descriptor(), kind.Number()),
					)
				}

				return to.grant(rule)
			})
		},
	}
	resourceFlag(cmd, &resource, "repository")
	to.register(cmd, []string{
		"read",
	}, "what they may do: read, write, annotate, delete, promote, manage")

	return cmd
}

func permissionRevokeCmd(g *globals) *cobra.Command {
	var resource string

	from := grantees{}

	cmd := &cobra.Command{
		Use:   "revoke <name>",
		Short: "Take access through a permission away from users and groups",
		Long: "Takes users and groups out of a permission or, with --actions, takes only those actions from them. They " +
			"keep what other permissions, groups and projects allow.",
		Example: "  relic permission revoke npm-users --users bob\n" +
			"  relic permission revoke npm-users --groups developers --actions write",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return changePermission(cmd, g, args[0], func(_ *client, p *relicv1.Permission) error {
				rules := p.GetRules()

				if resource != "" {
					kind, err := parseResource(resource)
					if err != nil {
						return err
					}

					rules = slices.DeleteFunc(slices.Clone(rules), func(r *relicv1.PermissionRule) bool {
						return r.GetResource() != kind
					})
				}

				return from.revoke(args[0], rules)
			})
		},
	}
	resourceFlag(cmd, &resource, "")
	from.register(cmd, nil, "take only these actions (default all)")

	return cmd
}

func permissionRule(p *relicv1.Permission, resource relicv1.ResourceKind) *relicv1.PermissionRule {
	for _, rule := range p.GetRules() {
		if rule.GetResource() == resource {
			return rule
		}
	}

	return nil
}

func changePermission(
	cmd *cobra.Command,
	g *globals,
	name string,
	change func(*client, *relicv1.Permission) error,
) error {
	c, err := g.dial()
	if err != nil {
		return err
	}

	if err := changeItem(cmd.Context(), c, "permission", name, func(p *relicv1.Permission) error {
		return change(c, p)
	}); err != nil {
		return err
	}

	return printPermission(cmd, c, name)
}

func printPermission(cmd *cobra.Command, c *client, name string) error {
	saved, err := getResource[*relicv1.Permission](cmd.Context(), c, "permission", name)
	if err != nil {
		return err
	}

	return permissionTable([]proto.Message{
		saved,
	}).Print(cmd.OutOrStdout())
}

func permissionTable(items []proto.Message) terminal.Table {
	table := terminal.Table{
		Headers: []string{
			"PERMISSION",
			"WHO",
			"MAY",
			"IN",
			"PATHS",
		},
	}

	for _, m := range items {
		p, _ := m.(*relicv1.Permission)

		for _, rule := range p.GetRules() {
			grants := rule.GetGrants()
			if len(grants) == 0 {
				grants = []*relicv1.PermissionGrant{
					{},
				}
			}

			for _, grant := range grants {
				actions := make([]string, 0, len(grant.GetActions()))
				for _, a := range grant.GetActions() {
					actions = append(actions, enumText(a.Descriptor(), a.Number()))
				}

				table.Rows = append(table.Rows, []string{
					p.GetName(),
					principalText(grant),
					strings.Join(actions, ", "),
					coveredText(rule),
					pathsText(rule),
				})
			}
		}

		if len(p.GetRules()) == 0 {
			table.Rows = append(table.Rows, []string{
				p.GetName(),
				"",
				"",
				"",
				"",
			})
		}
	}

	return table
}

func coveredText(rule *relicv1.PermissionRule) string {
	covered := make([]string, 0, len(rule.GetSelector().GetSets())+len(rule.GetSelector().GetRepositories()))

	for _, set := range rule.GetSelector().GetSets() {
		if set == relicv1.RepositorySet_REPOSITORY_SET_ALL {
			covered = append(covered, "all repositories")
		} else {
			covered = append(covered, "all "+enumText(set.Descriptor(), set.Number())+" repositories")
		}
	}

	covered = append(covered, rule.GetSelector().GetRepositories()...)
	text := strings.Join(covered, ", ")

	switch rule.GetResource() {
	case relicv1.ResourceKind_RESOURCE_KIND_BUILD:
		return "builds in " + text
	case relicv1.ResourceKind_RESOURCE_KIND_RELEASE:
		return "releases in " + text
	default:
		return text
	}
}

func pathsText(rule *relicv1.PermissionRule) string {
	paths := "all"
	if len(rule.GetInclude()) > 0 {
		paths = strings.Join(rule.GetInclude(), ", ")
	}

	if len(rule.GetExclude()) > 0 {
		paths += " except " + strings.Join(rule.GetExclude(), ", ")
	}

	return paths
}
