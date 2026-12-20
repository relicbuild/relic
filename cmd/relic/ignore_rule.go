package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func ignoreRuleCmd(g *globals) *cobra.Command {
	return group("ignore-rule", "Leave findings that do not apply out of violations", "",
		ignoreRuleCreateCmd(g),
		ignoreRuleListCmd(g),
		deleteNamedCmd(g, deletion{
			command:     "security ignore-rule",
			argument:    "id",
			singular:    "ignore rule",
			plural:      "ignore rules",
			consequence: "The findings they cover raise violations again.",
			example:     "0192f7a0-5b1c-7cc2-9d2e-3f1a2b4c5d6e",
			find:        findIgnoreRule,
			delete: func(ctx context.Context, c *client, id string) error {
				_, err := c.scans.DeleteIgnoreRule(ctx, &relicv1.DeleteIgnoreRuleRequest{
					Id: id,
				})

				return err
			},
		}),
	)
}

func findIgnoreRule(ctx context.Context, c *client, id string) error {
	res, err := c.scans.ListIgnoreRules(ctx, &relicv1.ListIgnoreRulesRequest{})
	if err != nil {
		return err
	}

	if !slices.ContainsFunc(res.GetRules(), func(rule *relicv1.IgnoreRule) bool {
		return rule.GetId() == id
	}) {
		return connect.Errorf(connect.CodeNotFound, "%s not found", id)
	}

	return nil
}

// findingFlags register the filters that say which findings a rule is about.
func findingFlags(cmd *cobra.Command, rule *relicv1.IgnoreRule) {
	f := cmd.Flags()
	f.StringSliceVar(&rule.Packages, "package", nil, "package URLs; one without a version matches every version")
	f.StringSliceVar(&rule.Vulnerabilities, "vulnerability", nil, "vulnerability IDs")
	f.StringSliceVar(&rule.Cves, "cve", nil, "CVE IDs")
	f.StringSliceVar(&rule.Licenses, "license", nil, "license IDs")
	f.StringSliceVar(&rule.ArtifactPaths, "artifact-path", nil, "<repository>/<path> prefixes")
	f.StringSliceVar(&rule.Watches, "watch", nil, "watches the rule is limited to")
	f.StringSliceVar(&rule.Policies, "policy", nil, "policies the rule is limited to")
}

func ignoreRuleCreateCmd(g *globals) *cobra.Command {
	var (
		rule   relicv1.IgnoreRule
		builds []string
		days   int
		output string
	)

	filters := []string{
		"package",
		"vulnerability",
		"cve",
		"license",
		"artifact-path",
		"watch",
		"policy",
		"build",
	}

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an ignore rule",
		Long: "Creates a rule for findings that do not apply: they no longer raise violations. A finding must match " +
			"every kind of filter you give. Without --expires-days the rule stays until you delete it.\n" +
			"Users who are not administrators ask for one with relic security waiver request.",
		Example: "  relic security ignore-rule create --package pkg:npm/lodash@4.17.15 --cve CVE-2020-8203 --expires-days 30 \\\n" +
			"    --notes 'the vulnerable function is not used'",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("expires-days") && days < 1 {
				return fmt.Errorf("--expires-days %d: use 1 or more", days)
			}

			if days > 0 {
				rule.Expires = timestamppb.New(time.Now().AddDate(0, 0, days))
			}

			for _, build := range builds {
				name, number, err := parseBuildRef(build)
				if err != nil {
					return fmt.Errorf("%w; <name>/* is every run", err)
				}

				if number == "*" {
					number = ""
				}

				rule.Builds = append(rule.Builds, &relicv1.IgnoredBuild{
					Name:   name,
					Number: number,
				})
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.scans.CreateIgnoreRule(cmd.Context(), &relicv1.CreateIgnoreRuleRequest{
				Rule: &rule,
			})
			if err != nil {
				return fmt.Errorf("create the ignore rule: %w", err)
			}

			return printMessage(cmd.OutOrStdout(), output, res.GetRule(), func(w io.Writer) error {
				_, err := fmt.Fprintf(w, "Created ignore rule %s\n", res.GetRule().GetId())

				return err
			})
		},
	}
	findingFlags(cmd, &rule)
	cmd.Flags().
		StringSliceVar(&builds, "build", nil, "builds the rule is limited to: <name>/<number>, or <name>/* for every run")
	cmd.Flags().StringVar(&rule.Notes, "notes", "", "why the findings do not apply")
	cmd.Flags().IntVar(&days, "expires-days", 0, "end the rule after this many days")
	cmd.MarkFlagsOneRequired(filters...)
	outputFlag(cmd, &output)

	return cmd
}

func ignoreRuleListCmd(g *globals) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the ignore rules",
		Example: "  relic security ignore-rule list\n  relic security ignore-rule list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.scans.ListIgnoreRules(cmd.Context(), &relicv1.ListIgnoreRulesRequest{})
			if err != nil {
				return fmt.Errorf("list ignore rules: %w", err)
			}

			return printMessage(cmd.OutOrStdout(), output, res, func(w io.Writer) error {
				table := terminal.Table{
					Headers: []string{
						"ID",
						"FILTERS",
						"EXPIRES",
						"NOTES",
					},
				}

				for _, rule := range res.GetRules() {
					table.Rows = append(table.Rows, []string{
						rule.GetId(),
						tableCell(ruleFilters(rule)),
						localTime(rule.GetExpires(), time.DateOnly),
						tableCell(rule.GetNotes()),
					})
				}

				return table.Print(w)
			})
		},
	}
	outputFlag(cmd, &output)

	return cmd
}
