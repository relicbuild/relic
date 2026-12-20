package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func ldapCmd(g *globals) *cobra.Command {
	return group("ldap", "Let people sign in with the accounts of an LDAP directory", "",
		ldapCommands.createCmd(g),
		resourceListCmd(g, "ldapserver", nil),
		resourceGetCmd(g, "ldapserver", ldapServerDetails),
		ldapCommands.updateCmd(g),
		ldapTestCmd(g),
		group("group-mapping", "Copy the groups of an LDAP directory to Relic", "",
			ldapGroupMappingCommands.createCmd(g),
			resourceListCmd(g, "ldapgroupmapping", nil),
			resourceGetCmd(g, "ldapgroupmapping", ldapGroupMappingDetails),
			ldapGroupMappingCommands.updateCmd(g),
			resourceDeleteCmd(g, "ldapgroupmapping", "Sign-ins no longer read these groups; the groups stay."),
		),
		resourceDeleteCmd(g, "ldapserver", "Its users can no longer sign in."),
	)
}

var ldapCommands = resourceCommands[*relicv1.LdapServer]{
	alias: "ldapserver",
	create: commandText{
		short: "Add an LDAP server",
		long: "Adds an LDAP directory people sign in with. Relic finds a user with --search-filter or builds the " +
			"user's DN with --user-dn-pattern; {0} stands for the user name.\n" +
			"With --manager-dn it asks for that account's password on a terminal; --manager-password-stdin reads it " +
			"from standard input. relic ldap test tries a sign-in.",
		example: "  relic ldap create corp --url ldaps://ldap.example.com/dc=example,dc=com --search-filter '(uid={0})' \\\n" +
			"    --search-base ou=people --manager-dn cn=relic,dc=example,dc=com --auto-create-users",
	},
	update: commandText{
		short:   "Change an LDAP server",
		long:    "Changes the settings you name and keeps the others, and the manager password.",
		example: "  relic ldap update corp --search-base ou=staff\n  relic ldap update corp --disabled",
	},
	settings: func(s *settingFlags[*relicv1.LdapServer]) {
		s.text("url", "ldaps://<host>/<base DN>, or ldap://", func(l *relicv1.LdapServer) *string {
			return &l.Url
		})
		s.text(
			"user-dn-pattern",
			"the DN of a user below the base DN, such as uid={0},ou=people",
			func(l *relicv1.LdapServer) *string {
				return &l.UserDnPattern
			},
		)
		s.text("search-filter", "the filter that finds a user, such as (uid={0})", func(l *relicv1.LdapServer) *string {
			return &ldapSearch(l).Filter
		})
		s.text("search-base", "where to search, below the base DN", func(l *relicv1.LdapServer) *string {
			return &ldapSearch(l).Base
		})
		s.flag("search-subtree", "search below the search base too", func(l *relicv1.LdapServer) *bool {
			return &ldapSearch(l).SubTree
		})
		s.text("manager-dn", "the account that searches", func(l *relicv1.LdapServer) *string {
			return &ldapSearch(l).ManagerDn
		})
		s.secret(
			"manager-password-stdin",
			"read that account's password from standard input",
			func(l *relicv1.LdapServer) *string {
				return &ldapSearch(l).ManagerPassword
			},
		)
		s.text("email-attribute", "the attribute with the email address", func(l *relicv1.LdapServer) *string {
			return &l.EmailAttribute
		})
		s.flag(
			"auto-create-users",
			"create a Relic user when somebody signs in for the first time",
			func(l *relicv1.LdapServer) *bool {
				return &l.AutoCreateUser
			},
		)
		s.flag("start-tls", "encrypt an ldap:// connection with StartTLS", func(l *relicv1.LdapServer) *bool {
			return &l.StartTls
		})
		s.disabled("do not use it for sign-ins", func(l *relicv1.LdapServer) *bool {
			return &l.Enabled
		})
	},
	blank: func(name string) *relicv1.LdapServer {
		return &relicv1.LdapServer{
			Name:           name,
			Enabled:        true,
			EmailAttribute: "mail",
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.LdapServer) error {
		_ = cmd.MarkFlagRequired("url")
		cmd.MarkFlagsOneRequired("user-dn-pattern", "search-filter")
		showDefault(cmd, "search-subtree", "true")
		showDefault(cmd, "email-attribute", "mail")

		return func(l *relicv1.LdapServer) error {
			if l.GetSearch().GetManagerDn() == "" {
				return nil
			}

			return askSecret(
				cmd,
				"manager-password-stdin",
				"Password of "+l.GetSearch().GetManagerDn()+": ",
				&l.GetSearch().ManagerPassword,
			)
		}
	},
	next: func(cmd *cobra.Command, _ *client, l *relicv1.LdapServer) error {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "\nTry a sign-in:\n  relic ldap test %s <user>\n", l.GetName())

		return err
	},
}

// showDefault makes the help say what create uses when the flag is not given.
func showDefault(cmd *cobra.Command, flag, value string) {
	cmd.Flags().Lookup(flag).DefValue = value
}

func ldapSearch(l *relicv1.LdapServer) *relicv1.LdapUserSearch {
	if l.GetSearch() == nil {
		l.Search = &relicv1.LdapUserSearch{
			SubTree: true,
		}
	}

	return l.GetSearch()
}

func ldapServerDetails(m proto.Message) terminal.Table {
	l, _ := m.(*relicv1.LdapServer)
	table := newSettingsTable()

	table.text("name", l.GetName())
	table.enabled(l.GetEnabled())
	table.text("url", l.GetUrl())
	table.text("user dn pattern", l.GetUserDnPattern())
	table.text("search filter", l.GetSearch().GetFilter())
	table.text("search base", l.GetSearch().GetBase())
	table.flag("search subtree", l.GetSearch().GetSubTree())
	table.text("manager dn", l.GetSearch().GetManagerDn())
	table.flag("manager password stored", l.GetHasManagerPassword())
	table.text("email attribute", l.GetEmailAttribute())
	table.flag("auto-create users", l.GetAutoCreateUser())
	table.flag("start tls", l.GetStartTls())

	return table.Table
}

func ldapTestCmd(g *globals) *cobra.Command {
	var (
		passwordStdin bool
		output        string
	)

	cmd := &cobra.Command{
		Use:   "test <name> <user>",
		Short: "Try a sign-in with an LDAP server",
		Long: "Signs a user in to the directory with the stored settings, without creating the user in Relic, and shows " +
			"the groups it finds. It asks for the user's password on a terminal; --password-stdin reads it from " +
			"standard input.",
		Example: "  relic ldap test corp alice",
		Args:    cobra.ExactArgs(2),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			server, err := getResource[*relicv1.LdapServer](cmd.Context(), c, "ldapserver", args[0])
			if err != nil {
				return err
			}

			password, err := readPassword(cmd, passwordStdin)
			if err != nil {
				return err
			}

			res, err := c.ldap.TestLdapSignIn(cmd.Context(), &relicv1.TestLdapSignInRequest{
				LdapServer: server,
				Username:   args[1],
				Password:   password,
			})
			if err != nil {
				return fmt.Errorf("test %s: %w", args[0], err)
			}

			if !res.GetOk() {
				return errors.New(res.GetError())
			}

			return printMessage(cmd.OutOrStdout(), output, res, func(w io.Writer) error {
				table := newSettingsTable()
				table.text("dn", res.GetDn())
				table.text("email", res.GetEmail())
				table.list("groups", res.GetGroups())

				return table.Print(w)
			})
		},
	}
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the user's password from standard input")
	outputFlag(cmd, &output)

	return cmd
}

var ldapGroupMappingCommands = resourceCommands[*relicv1.LdapGroupMapping]{
	alias: "ldapgroupmapping",
	create: commandText{
		short: "Create a group mapping",
		long: "Creates a mapping that finds a user's groups in the directory at each sign-in. Strategy static reads " +
			"groups that list their members, dynamic reads an attribute of the user that lists the groups, and " +
			"hierarchy takes the organizational units of the user's DN.",
		example: "  relic ldap group-mapping create corp-groups --ldap-server corp --base-dn ou=groups --filter '(objectClass=groupOfUniqueNames)'\n" +
			"  relic ldap group-mapping create corp-groups --ldap-server corp --strategy dynamic",
	},
	update: commandText{
		short: "Change a group mapping",
		long: "Changes the settings you name and keeps the others. With another --strategy, attributes that have the " +
			"old strategy's default get the new one's.",
		example: "  relic ldap group-mapping update corp-groups --base-dn ou=teams",
	},
	settings: func(s *settingFlags[*relicv1.LdapGroupMapping]) {
		s.text("ldap-server", "the LDAP server it reads", func(l *relicv1.LdapGroupMapping) *string {
			return &l.LdapServer
		})
		s.choice(
			"strategy",
			"static, dynamic or hierarchy (default static)",
			func(l *relicv1.LdapGroupMapping) *relicv1.GroupStrategy {
				return &l.Strategy
			},
		)
		s.text(
			"base-dn",
			"where the groups are, below the server's base DN",
			func(l *relicv1.LdapGroupMapping) *string {
				return &l.BaseDn
			},
		)
		s.text("filter", "the filter that finds groups", func(l *relicv1.LdapGroupMapping) *string {
			return &l.Filter
		})
		s.flag("subtree", "search below the base DN too", func(l *relicv1.LdapGroupMapping) *bool {
			return &l.SubTree
		})
		s.text(
			"name-attribute",
			"the attribute with the group's name (default cn, with hierarchy ou)",
			func(l *relicv1.LdapGroupMapping) *string {
				return &l.NameAttribute
			},
		)
		s.text(
			"member-attribute",
			"the attribute that lists a group's members (default uniqueMember), or with dynamic a user's groups (default memberOf)",
			func(l *relicv1.LdapGroupMapping) *string {
				return &l.MemberAttribute
			},
		)
		s.text(
			"description-attribute",
			"the attribute with the group's description",
			func(l *relicv1.LdapGroupMapping) *string {
				return &l.DescriptionAttribute
			},
		)
	},
	adjust: adjustGroupAttributes,
	blank: func(name string) *relicv1.LdapGroupMapping {
		return &relicv1.LdapGroupMapping{
			Name:    name,
			SubTree: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.LdapGroupMapping) error {
		_ = cmd.MarkFlagRequired("ldap-server")
		showDefault(cmd, "subtree", "true")

		return func(l *relicv1.LdapGroupMapping) error {
			nameAttribute, memberAttribute := defaultGroupAttributes(l.GetStrategy())
			l.NameAttribute = cmp.Or(l.GetNameAttribute(), nameAttribute)
			l.MemberAttribute = cmp.Or(l.GetMemberAttribute(), memberAttribute)

			return nil
		}
	},
}

// defaultGroupAttributes are the attributes a strategy reads the group's name and its members, or the user's
// groups, from.
func defaultGroupAttributes(strategy relicv1.GroupStrategy) (name, member string) {
	switch strategy {
	case relicv1.GroupStrategy_GROUP_STRATEGY_DYNAMIC:
		return "cn", "memberOf"
	case relicv1.GroupStrategy_GROUP_STRATEGY_HIERARCHY:
		return "ou", ""
	default:
		return "cn", "uniqueMember"
	}
}

// adjustGroupAttributes replaces the old strategy's default attributes with the new one's.
func adjustGroupAttributes(cmd *cobra.Command, before, after *relicv1.LdapGroupMapping) {
	if before.GetStrategy() == after.GetStrategy() {
		return
	}

	oldName, oldMember := defaultGroupAttributes(before.GetStrategy())
	newName, newMember := defaultGroupAttributes(after.GetStrategy())

	if after.GetNameAttribute() == oldName && !cmd.Flags().Changed("name-attribute") {
		after.NameAttribute = newName
	}

	if after.GetMemberAttribute() == oldMember && !cmd.Flags().Changed("member-attribute") {
		after.MemberAttribute = newMember
	}
}

func ldapGroupMappingDetails(m proto.Message) terminal.Table {
	l, _ := m.(*relicv1.LdapGroupMapping)
	table := newSettingsTable()

	table.text("name", l.GetName())
	table.text("ldap server", l.GetLdapServer())
	table.choice("strategy", l.GetStrategy())
	table.text("base dn", l.GetBaseDn())
	table.text("filter", l.GetFilter())
	table.flag("subtree", l.GetSubTree())
	table.text("name attribute", l.GetNameAttribute())
	table.text("member attribute", l.GetMemberAttribute())
	table.text("description attribute", l.GetDescriptionAttribute())

	return table.Table
}
