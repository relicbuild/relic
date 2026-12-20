package main

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func workloadIdentityCmd(g *globals) *cobra.Command {
	return group("workload-identity", "Let CI jobs sign in with their own identity instead of a stored token", "",
		workloadIdentityCommands.createCmd(g),
		resourceListCmd(g, "workloadidentity", nil),
		resourceGetCmd(g, "workloadidentity", workloadIdentityDetails),
		workloadIdentityCommands.updateCmd(g),
		workloadRuleAddCmd(g),
		workloadRuleRemoveCmd(g),
		resourceDeleteCmd(g, "workloadidentity", "The jobs that use them can no longer sign in."),
	)
}

var workloadIdentityCommands = resourceCommands[*relicv1.WorkloadIdentity]{
	alias: "workloadidentity",
	create: commandText{
		short: "Trust the identity tokens of a CI system",
		long: "Trusts an issuer of identity tokens, such as GitHub Actions, and adds the first rule: a job whose " +
			"token has every --claim signs in as --user. The value of a claim may hold * and **.\n" +
			"relic workload-identity rule-add adds more rules; the first that matches decides.",
		example: "  relic workload-identity create github --issuer https://token.actions.githubusercontent.com \\\n" +
			"    --audience https://relic.example.com --claim 'repository=acme/*' --claim ref=refs/heads/main --user ci",
	},
	update: commandText{
		short: "Change a workload identity",
		long: "Changes the settings you name and keeps the others. relic workload-identity rule-add and rule-remove " +
			"change the rules.",
		example: "  relic workload-identity update github --token-lifetime-minutes 15\n" +
			"  relic workload-identity update github --disabled",
	},
	settings: func(s *settingFlags[*relicv1.WorkloadIdentity]) {
		s.text("issuer", "the issuer of the tokens", func(w *relicv1.WorkloadIdentity) *string {
			return &w.Issuer
		})
		s.text("audience", "the audience the tokens must name", func(w *relicv1.WorkloadIdentity) *string {
			return &w.Audience
		})
		s.file(
			"jwks-file",
			"a file with the issuer's public keys, for an issuer Relic cannot reach; - is standard input",
			func(w *relicv1.WorkloadIdentity) *string {
				return &w.Jwks
			},
		)
		s.number(
			"token-lifetime-minutes",
			"how long a job stays signed in, 60 at most; 0 for 60",
			func(w *relicv1.WorkloadIdentity) *int32 {
				return &w.TokenLifetimeMinutes
			},
		)
		s.disabled("accept none of its tokens", func(w *relicv1.WorkloadIdentity) *bool {
			return &w.Enabled
		})
	},
	blank: func(name string) *relicv1.WorkloadIdentity {
		return &relicv1.WorkloadIdentity{
			Name:    name,
			Enabled: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.WorkloadIdentity) error {
		rule := workloadRuleFlags{}
		rule.register(cmd)

		_ = cmd.MarkFlagRequired("issuer")
		_ = cmd.MarkFlagRequired("audience")

		return func(w *relicv1.WorkloadIdentity) error {
			first, err := rule.parse()
			w.Rules = []*relicv1.WorkloadRule{
				first,
			}

			return err
		}
	},
}

type workloadRuleFlags struct {
	claims, groups []string
	user           string
}

func (f *workloadRuleFlags) register(cmd *cobra.Command) {
	cmd.Flags().
		StringArrayVar(&f.claims, "claim", nil, "a claim the token must have, as <name>=<value>; repeat it for more")
	cmd.Flags().StringVar(&f.user, "user", "", "the Relic user a matching job signs in as")
	cmd.Flags().StringSliceVar(&f.groups, "groups", nil, "give the job only these of the user's groups")

	_ = cmd.MarkFlagRequired("claim")
	_ = cmd.MarkFlagRequired("user")
}

func (f *workloadRuleFlags) parse() (*relicv1.WorkloadRule, error) {
	rule := &relicv1.WorkloadRule{
		Claims: map[string]string{},
		User:   f.user,
		Groups: f.groups,
	}

	for _, claim := range f.claims {
		name, value, ok := strings.Cut(claim, "=")
		if !ok || name == "" || value == "" {
			return nil, fmt.Errorf("--claim %q: write it as <name>=<value>", claim)
		}

		if _, ok := rule.GetClaims()[name]; ok {
			return nil, fmt.Errorf("--claim %s is given twice: add another rule for the other value", name)
		}

		rule.Claims[name] = value
	}

	return rule, nil
}

func workloadRuleAddCmd(g *globals) *cobra.Command {
	flags := workloadRuleFlags{}

	cmd := &cobra.Command{
		Use:     "rule-add <workload-identity>",
		Short:   "Add a rule after the others",
		Example: "  relic workload-identity rule-add github --claim repository=acme/docs --user docs-ci",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rule, err := flags.parse()
			if err != nil {
				return err
			}

			return changeResource(
				cmd,
				g,
				"workloadidentity",
				args[0],
				func(_ *client, w *relicv1.WorkloadIdentity) error {
					w.Rules = append(w.Rules, rule)

					return nil
				},
			)
		},
	}
	flags.register(cmd)

	return cmd
}

func workloadRuleRemoveCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "rule-remove <workload-identity> <number>",
		Short: "Remove a rule",
		Long: "Removes the rule with the number relic workload-identity get shows. A workload identity keeps at least " +
			"one rule.",
		Example: "  relic workload-identity rule-remove github 2",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			number, err := strconv.Atoi(args[1])
			if err != nil || number < 1 {
				return fmt.Errorf(
					"%q is not the number of a rule: relic workload-identity get %s lists them",
					args[1],
					args[0],
				)
			}

			return changeResource(
				cmd,
				g,
				"workloadidentity",
				args[0],
				func(_ *client, w *relicv1.WorkloadIdentity) error {
					switch {
					case number > len(w.GetRules()):
						return fmt.Errorf("%s has %d rules", args[0], len(w.GetRules()))
					case len(w.GetRules()) == 1:
						return fmt.Errorf(
							"it is the only rule of %s: relic workload-identity delete %s",
							args[0],
							args[0],
						)
					}

					w.Rules = slices.Delete(w.GetRules(), number-1, number)

					return nil
				},
			)
		},
	}
}

func workloadIdentityDetails(m proto.Message) terminal.Table {
	w, _ := m.(*relicv1.WorkloadIdentity)
	table := newSettingsTable()

	table.text("name", w.GetName())
	table.enabled(w.GetEnabled())
	table.text("issuer", w.GetIssuer())
	table.text("audience", w.GetAudience())
	table.flag("keys from a file", w.GetJwks() != "")
	table.number("token lifetime minutes", int64(w.GetTokenLifetimeMinutes()))

	for i, rule := range w.GetRules() {
		claims := make([]string, 0, len(rule.GetClaims()))
		for _, name := range slices.Sorted(maps.Keys(rule.GetClaims())) {
			claims = append(claims, name+"="+rule.GetClaims()[name])
		}

		signsIn := strings.Join(claims, ", ") + ": signs in as " + rule.GetUser()
		if len(rule.GetGroups()) > 0 {
			signsIn += " with the groups " + strings.Join(rule.GetGroups(), ", ")
		}

		table.text("rule "+strconv.Itoa(i+1), signsIn)
	}

	return table.Table
}
