package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

var decisionKindNames = map[string]relicv1.PolicyDecisionKind{
	"":         relicv1.PolicyDecisionKind_POLICY_DECISION_KIND_UNSPECIFIED,
	"download": relicv1.PolicyDecisionKind_POLICY_DECISION_KIND_DOWNLOAD,
	"build":    relicv1.PolicyDecisionKind_POLICY_DECISION_KIND_BUILD,
	"release":  relicv1.PolicyDecisionKind_POLICY_DECISION_KIND_RELEASE,
}

func decisionsCmd(g *globals) *cobra.Command {
	var (
		kind   string
		limit  int32
		output string
	)

	cmd := &cobra.Command{
		Use:     "decisions",
		Short:   "List the policy decisions that blocked downloads, builds and promotions",
		Example: "  relic security decisions\n  relic security decisions --kind download -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			k, ok := decisionKindNames[kind]
			if !ok {
				return fmt.Errorf("unknown kind %q: download, build or release", kind)
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.policyDecisions.ListPolicyDecisions(
				cmd.Context(),
				&relicv1.ListPolicyDecisionsRequest{
					Kind:  k,
					Limit: limit,
				},
			)
			if err != nil {
				return fmt.Errorf("list decisions: %w", err)
			}

			return printMessage(cmd.OutOrStdout(), output, res, func(w io.Writer) error {
				table := terminal.Table{
					Headers: []string{
						"KIND",
						"SUBJECT",
						"POLICY",
						"RULE",
						"COUNT",
						"LAST",
						"REASON",
					},
					RightAligned: []int{
						4,
					},
				}

				for _, d := range res.GetDecisions() {
					table.Rows = append(table.Rows, []string{
						strings.ToLower(strings.TrimPrefix(d.GetKind().String(), "POLICY_DECISION_KIND_")),
						d.GetSubject(),
						d.GetPolicy(),
						d.GetRule(),
						strconv.FormatInt(int64(d.GetCount()), 10),
						d.GetLastSeen().AsTime().Local().Format(time.DateTime),
						tableCell(d.GetReason()),
					})
				}

				return table.Print(w)
			})
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "download, build or release")
	cmd.Flags().Int32Var(&limit, "limit", 500, "the most decisions to list")
	_ = cmd.RegisterFlagCompletionFunc(
		"kind",
		cobra.FixedCompletions(
			[]string{
				"download",
				"build",
				"release",
			},
			cobra.ShellCompDirectiveNoFileComp,
		),
	)
	outputFlag(cmd, &output)

	return cmd
}

func policyPreviewCmd(g *globals) *cobra.Command {
	var (
		files        []string
		repositories []string
		limit        int32
		output       string
	)

	cmd := &cobra.Command{
		Use:   "preview [policy]...",
		Short: "List the stored files policies would raise violations on",
		Long: "Compares policies with the findings Relic Scan has stored and lists the files they would raise " +
			"violations on, whatever watches apply them. Name stored policies, or give YAML files with -f to try " +
			"policies that are not saved yet.",
		Example: "  relic security policy preview baseline\n" +
			"  relic security policy preview -f policies/critical.yaml\n" +
			"  relic security policy preview -f policies.yaml -o json --repository libs-release",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args)+len(files) == 0 {
				return errors.New("name a policy, or a YAML file with -f")
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			policies, err := previewedPolicies(cmd, c, args, files)
			if err != nil {
				return err
			}

			out := &relicv1.PreviewPolicyResponse{}

			for _, p := range policies {
				res, err := c.policyDecisions.PreviewPolicy(
					cmd.Context(),
					&relicv1.PreviewPolicyRequest{
						Policy:       p,
						Repositories: repositories,
						Limit:        limit,
					},
				)
				if err != nil {
					return fmt.Errorf("preview %s: %w", p.GetName(), err)
				}

				out.Hits = append(out.Hits, res.GetHits()...)
				out.Truncated = out.Truncated || res.GetTruncated()
			}

			return printMessage(cmd.OutOrStdout(), output, out, func(w io.Writer) error {
				return printPreview(w, out)
			})
		},
	}
	cmd.Flags().
		StringSliceVarP(&files, "filename", "f", nil, "YAML file with relic.build/v1 Policy resources; - reads standard input")
	cmd.Flags().StringSliceVar(&repositories, "repository", nil, "preview only these repositories")
	cmd.Flags().Int32Var(&limit, "limit", 1000, "the most violations to list per policy")
	outputFlag(cmd, &output)

	return cmd
}

func previewedPolicies(cmd *cobra.Command, c *client, names, files []string) ([]*relicv1.Policy, error) {
	policies := make([]*relicv1.Policy, 0, len(names))

	for _, name := range names {
		p, err := getResource[*relicv1.Policy](cmd.Context(), c, "policy", name)
		if err != nil {
			return nil, err
		}

		policies = append(policies, p)
	}

	if len(files) == 0 {
		return policies, nil
	}

	docs, err := readDocuments(files, cmd.InOrStdin())
	if err != nil {
		return nil, err
	}

	for _, d := range docs {
		if p, ok := d.msg.(*relicv1.Policy); ok {
			policies = append(policies, p)
		}
	}

	if len(policies) == len(names) {
		return nil, errors.New("the files hold no Policy")
	}

	return policies, nil
}

func printPreview(w io.Writer, out *relicv1.PreviewPolicyResponse) error {
	table := terminal.Table{
		Headers: []string{
			"FILE",
			"RULE",
			"ACTIONS",
			"ISSUE",
		},
	}

	for _, h := range out.GetHits() {
		var actions []string
		if h.GetFailBuild() {
			actions = append(actions, "fail build")
		}

		if h.GetBlockDownload() {
			actions = append(actions, "block download")
		}

		table.Rows = append(table.Rows, []string{
			h.GetRepository() + "/" + h.GetPath(),
			h.GetRule(),
			strings.Join(actions, ", "),
			tableCell(h.GetIssue()),
		})
	}

	if err := table.Print(w); err != nil {
		return err
	}

	_, err := fmt.Fprintf(w, "%d violations", len(out.GetHits()))
	if err == nil && out.GetTruncated() {
		_, err = fmt.Fprint(w, " (more not listed)")
	}

	if err == nil {
		_, err = fmt.Fprintln(w)
	}

	return err
}
