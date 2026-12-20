package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func policyCmd(g *globals) *cobra.Command {
	return group("policy", "Decide which findings matter: create, change and preview policies", "",
		policyCommands.createCmd(g),
		resourceListCmd(g, "policy", nil),
		resourceGetCmd(g, "policy", policyDetails),
		policyCommands.updateCmd(g),
		policyRuleAddCmd(g),
		policyRuleUpdateCmd(g),
		policyRuleRemoveCmd(g),
		policyPreviewCmd(g),
		resourceDeleteCmd(g, "policy", "Watches that use them stop applying them."),
	)
}

var policyCriteria = []string{
	"min-severity",
	"cvss-from",
	"cvss-to",
	"malicious",
	"secrets",
	"live-secrets",
	"misconfigurations",
	"end-of-life",
	"unmaintained",
	"condition",
	"allowed-licenses",
	"banned-licenses",
}

const policyRuleHelp = "A rule looks for one thing: --min-severity, --cvss-from and --cvss-to, --malicious, --secrets, " +
	"--live-secrets, --misconfigurations, --end-of-life or --unmaintained; or, in a license policy, " +
	"--allowed-licenses or --banned-licenses. --condition, a CEL expression, narrows it or stands alone.\n" +
	"--fail-build, --block-download and --block-unscanned say what a match does besides raising a violation."

var policyCommands = resourceCommands[*relicv1.Policy]{
	alias: "policy",
	create: commandText{
		short: "Create a policy",
		long: "Creates a policy with one rule; relic security policy rule-add adds more.\n" + policyRuleHelp + "\n" +
			"A policy does nothing until a watch applies it to repositories or builds.",
		example: "  relic security policy create baseline --malicious --block-download\n" +
			"  relic security policy create critical --min-severity critical --fix-version-only --fail-build\n" +
			"  relic security policy create licenses --banned-licenses AGPL-3.0-only,SSPL-1.0 --fail-build",
	},
	update: commandText{
		short:   "Change a policy's description",
		long:    "Changes the description. relic security policy rule-add, rule-update and rule-remove change the rules.",
		example: "  relic security policy update baseline --description 'What every repository gets'",
	},
	settings: func(s *settingFlags[*relicv1.Policy]) {
		s.text("description", "what the policy is for", func(p *relicv1.Policy) *string {
			return &p.Description
		})
	},
	blank: func(name string) *relicv1.Policy {
		return &relicv1.Policy{
			Name: name,
			Kind: relicv1.PolicyKind_POLICY_KIND_SECURITY,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.Policy) error {
		settings := policyRuleFlags(cmd)
		name := cmd.Flags().String("rule", "", "the name of the rule (default the policy's name)")

		cmd.MarkFlagsOneRequired(policyCriteria...)

		return func(p *relicv1.Policy) error {
			rule := &relicv1.PolicyRule{
				Name: *name,
			}
			if rule.GetName() == "" {
				rule.Name = p.GetName()
			}

			if err := settings.apply(rule); err != nil {
				return err
			}

			p.Kind = policyKind(rule)
			p.Rules = []*relicv1.PolicyRule{
				rule,
			}

			return nil
		}
	},
	next: func(cmd *cobra.Command, _ *client, p *relicv1.Policy) error {
		_, err := fmt.Fprintf(
			cmd.OutOrStdout(),
			"\nSee what it would find, then apply it with a watch:\n"+
				"  relic security policy preview %[1]s\n"+
				"  relic security watch create <name> --policies %[1]s --all-repositories\n",
			p.GetName(),
		)

		return err
	},
}

func policyKind(rule *relicv1.PolicyRule) relicv1.PolicyKind {
	if len(rule.GetAllowedLicenses())+len(rule.GetBannedLicenses()) > 0 {
		return relicv1.PolicyKind_POLICY_KIND_LICENSE
	}

	return relicv1.PolicyKind_POLICY_KIND_SECURITY
}

func policyRuleFlags(cmd *cobra.Command) *settingFlags[*relicv1.PolicyRule] {
	s := newSettingFlags[*relicv1.PolicyRule](cmd)

	s.choice(
		"min-severity",
		"vulnerabilities of this severity or above: critical, high, medium or low",
		func(r *relicv1.PolicyRule) *relicv1.Severity {
			return &r.MinSeverity
		},
	)
	s.parsed(
		"cvss-from",
		"vulnerabilities with a CVSS score from this one",
		func(r *relicv1.PolicyRule, text string) error {
			if text == "" && r.GetCvssTo() == maxCVSS {
				r.CvssTo = nil
			}

			return setScore(&r.CvssFrom, text)
		},
	)
	s.parsed(
		"cvss-to",
		"vulnerabilities with a CVSS score up to this one",
		func(r *relicv1.PolicyRule, text string) error {
			if text == "" && r.GetCvssFrom() == 0 {
				r.CvssFrom = nil
			}

			return setScore(&r.CvssTo, text)
		},
	)
	s.flag("malicious", "malicious packages", func(r *relicv1.PolicyRule) *bool {
		return &r.Malicious
	})
	s.flag("secrets", "secrets found in files", func(r *relicv1.PolicyRule) *bool {
		return &r.Secrets
	})
	s.flag("live-secrets", "secrets their provider still accepts", func(r *relicv1.PolicyRule) *bool {
		return &r.LiveSecrets
	})
	s.flag(
		"misconfigurations",
		"misconfigurations, with --min-severity those at or above it",
		func(r *relicv1.PolicyRule) *bool {
			return &r.Misconfigurations
		},
	)
	s.flag(
		"end-of-life",
		"components past or near their end of life, with --min-severity those at or above it",
		func(r *relicv1.PolicyRule) *bool {
			return &r.EndOfLife
		},
	)
	s.flag("unmaintained", "deprecated and unmaintained packages", func(r *relicv1.PolicyRule) *bool {
		return &r.Unmaintained
	})
	s.list("allowed-licenses", "components with any other license", func(r *relicv1.PolicyRule) *[]string {
		return &r.AllowedLicenses
	})
	s.list("banned-licenses", "components with one of these licenses", func(r *relicv1.PolicyRule) *[]string {
		return &r.BannedLicenses
	})

	allowUnknown := cmd.Flags().Bool(
		"allow-unknown",
		true,
		"license rules: accept components without a known license; =false finds them too",
	)

	s.add("allow-unknown", func(r *relicv1.PolicyRule) error {
		r.AllowUnknown = allowUnknown

		return nil
	})
	s.text("condition", "a CEL expression over the finding", func(r *relicv1.PolicyRule) *string {
		return &r.Condition
	})
	s.flag("fix-version-only", "only vulnerabilities with a fixed version", func(r *relicv1.PolicyRule) *bool {
		return &r.FixVersionOnly
	})
	s.flag(
		"ignore-unreachable",
		"leave out Go vulnerabilities the program does not reach",
		func(r *relicv1.PolicyRule) *bool {
			return &r.IgnoreUnreachable
		},
	)
	s.number("priority", "the rule with the lowest number is applied first", func(r *relicv1.PolicyRule) *int32 {
		return &r.Priority
	})
	s.flag("fail-build", "fail builds and scans", func(r *relicv1.PolicyRule) *bool {
		return &r.FailBuild
	})
	s.flag("block-download", "refuse downloads", func(r *relicv1.PolicyRule) *bool {
		return &r.BlockDownload
	})
	s.flag("block-unscanned", "refuse downloads of files that are not scanned yet", func(r *relicv1.PolicyRule) *bool {
		return &r.BlockUnscanned
	})

	return s
}

func setScore(field **float64, text string) error {
	if text == "" {
		*field = nil

		return nil
	}

	score, err := strconv.ParseFloat(text, 64)
	if err != nil || score < 0 || score > maxCVSS {
		return fmt.Errorf("%q is not a CVSS score from 0 to 10", text)
	}

	*field = &score

	return nil
}

func ruleCommand(use, short, long, example string) *cobra.Command {
	return &cobra.Command{
		Use:     use,
		Short:   short,
		Long:    long,
		Example: example,
		Args:    cobra.ExactArgs(2),
	}
}

func policyRuleAddCmd(g *globals) *cobra.Command {
	cmd := ruleCommand(
		"rule-add <policy> <rule>",
		"Add a rule to a policy",
		policyRuleHelp,
		"  relic security policy rule-add baseline critical --min-severity critical --fail-build",
	)
	settings := policyRuleFlags(cmd)
	cmd.MarkFlagsOneRequired(policyCriteria...)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return changeResource(cmd, g, "policy", args[0], func(_ *client, p *relicv1.Policy) error {
			if policyRuleIndex(p, args[1]) >= 0 {
				return fmt.Errorf(
					"%s has a rule %s: change it with relic security policy rule-update",
					args[0],
					args[1],
				)
			}

			rule := &relicv1.PolicyRule{
				Name: args[1],
			}
			if err := settings.apply(rule); err != nil {
				return err
			}

			p.Rules = append(p.Rules, rule)

			return nil
		})
	}

	return cmd
}

func policyRuleUpdateCmd(g *globals) *cobra.Command {
	cmd := ruleCommand(
		"rule-update <policy> <rule>",
		"Change a rule of a policy",
		"Changes the settings you name and keeps the others; an empty value, or =false, clears one.\n"+policyRuleHelp,
		"  relic security policy rule-update baseline critical --min-severity high\n"+
			"  relic security policy rule-update baseline critical --fail-build=false",
	)
	settings := policyRuleFlags(cmd)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !settings.given() {
			return errors.New("nothing to change: name at least one setting, such as --min-severity")
		}

		return changeResource(cmd, g, "policy", args[0], func(_ *client, p *relicv1.Policy) error {
			i := policyRuleIndex(p, args[1])
			if i < 0 {
				return fmt.Errorf("%s has no rule %s", args[0], args[1])
			}

			return settings.apply(p.GetRules()[i])
		})
	}

	return cmd
}

func policyRuleRemoveCmd(g *globals) *cobra.Command {
	cmd := ruleCommand(
		"rule-remove <policy> <rule>",
		"Remove a rule from a policy",
		"Removes a rule. A policy keeps at least one: delete the policy to remove the last.",
		"  relic security policy rule-remove baseline critical",
	)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return changeResource(cmd, g, "policy", args[0], func(_ *client, p *relicv1.Policy) error {
			i := policyRuleIndex(p, args[1])

			switch {
			case i < 0:
				return fmt.Errorf("%s has no rule %s", args[0], args[1])
			case len(p.GetRules()) == 1:
				return fmt.Errorf(
					"%s is the only rule of %s: relic security policy delete %s",
					args[1],
					args[0],
					args[0],
				)
			}

			p.Rules = slices.Delete(p.GetRules(), i, i+1)

			return nil
		})
	}

	return cmd
}

func policyRuleIndex(p *relicv1.Policy, name string) int {
	return slices.IndexFunc(p.GetRules(), func(rule *relicv1.PolicyRule) bool {
		return rule.GetName() == name
	})
}

func policyDetails(m proto.Message) terminal.Table {
	p, _ := m.(*relicv1.Policy)
	table := newSettingsTable()

	table.text("name", p.GetName())
	table.choice("kind", p.GetKind())
	table.text("description", p.GetDescription())

	for _, rule := range p.GetRules() {
		table.text("rule "+rule.GetName(), ruleSummary(rule))
	}

	return table.Table
}

func ruleSummary(r *relicv1.PolicyRule) string {
	var criteria []string

	for _, criterion := range []struct {
		on   bool
		text string
	}{
		{
			r.GetMalicious(),
			"malicious packages",
		},
		{
			r.GetSecrets(),
			"secrets",
		},
		{
			r.GetLiveSecrets(),
			"live secrets",
		},
		{
			r.GetMisconfigurations(),
			"misconfigurations",
		},
		{
			r.GetEndOfLife(),
			"end of life",
		},
		{
			r.GetUnmaintained(),
			"unmaintained packages",
		},
	} {
		if criterion.on {
			criteria = append(criteria, criterion.text)
		}
	}

	if r.GetMinSeverity() != relicv1.Severity_SEVERITY_UNSPECIFIED {
		criteria = append(criteria, enumText(r.GetMinSeverity().Descriptor(), r.GetMinSeverity().Number())+" or above")
	}

	if r.CvssFrom != nil || r.CvssTo != nil {
		to := float64(maxCVSS)
		if r.CvssTo != nil {
			to = r.GetCvssTo()
		}

		criteria = append(criteria, fmt.Sprintf("CVSS %g to %g", r.GetCvssFrom(), to))
	}

	if len(r.GetAllowedLicenses()) > 0 {
		criteria = append(criteria, "licenses other than "+strings.Join(r.GetAllowedLicenses(), ", "))
	}

	if len(r.GetBannedLicenses()) > 0 {
		criteria = append(criteria, "licenses "+strings.Join(r.GetBannedLicenses(), ", "))
	}

	if r.GetCondition() != "" {
		criteria = append(criteria, "when "+r.GetCondition())
	}

	var actions []string

	for _, action := range []struct {
		on   bool
		text string
	}{
		{
			r.GetFixVersionOnly(),
			"only with a fix",
		},
		{
			r.GetIgnoreUnreachable(),
			"only reachable",
		},
		{
			r.AllowUnknown != nil && !r.GetAllowUnknown(),
			"unknown licenses too",
		},
		{
			r.GetFailBuild(),
			"fail builds",
		},
		{
			r.GetBlockDownload(),
			"block downloads",
		},
		{
			r.GetBlockUnscanned(),
			"block unscanned files",
		},
	} {
		if action.on {
			actions = append(actions, action.text)
		}
	}

	return strings.Join(append([]string{
		strings.Join(criteria, ", "),
	}, actions...), "; ")
}
