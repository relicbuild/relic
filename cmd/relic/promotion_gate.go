package main

import (
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func promotionGateCmd(g *globals) *cobra.Command {
	return group("gate", "Say what a release must meet before it enters an environment", "",
		promotionGateCommands.createCmd(g),
		resourceListCmd(g, "promotiongate", nil),
		resourceGetCmd(g, "promotiongate", promotionGateDetails),
		promotionGateCommands.updateCmd(g),
		resourceDeleteCmd(g, "promotiongate", "Releases enter the environment without meeting the condition."),
	)
}

var promotionGateCommands = resourceCommands[*relicv1.PromotionGate]{
	alias: "promotiongate",
	create: commandText{
		short: "Create a promotion gate",
		long: "Creates a gate: a release enters the environment only when the condition, a CEL expression, is true. It " +
			"can use release, environment, evidence, scan and signed.",
		example: "  relic release gate create clean --environment PROD --condition 'scan.critical == 0 && scan.malicious == 0'\n" +
			"  relic release gate create signed --environment PROD --condition signed",
	},
	update: commandText{
		short:   "Change a promotion gate",
		long:    "Changes the settings you name and keeps the others.",
		example: "  relic release gate update clean --condition 'scan.critical == 0 && scan.high == 0'",
	},
	settings: func(s *settingFlags[*relicv1.PromotionGate]) {
		s.text("environment", "the environment it guards", func(p *relicv1.PromotionGate) *string {
			return &p.Environment
		})
		s.text("condition", "the CEL expression that must be true", func(p *relicv1.PromotionGate) *string {
			return &p.Condition
		})
		s.text("description", "what the gate is for", func(p *relicv1.PromotionGate) *string {
			return &p.Description
		})
	},
	blank: func(name string) *relicv1.PromotionGate {
		return &relicv1.PromotionGate{
			Name: name,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.PromotionGate) error {
		_ = cmd.MarkFlagRequired("environment")
		_ = cmd.MarkFlagRequired("condition")

		return nothingToComplete
	},
}

func promotionGateDetails(m proto.Message) terminal.Table {
	p, _ := m.(*relicv1.PromotionGate)
	table := newSettingsTable()

	table.text("name", p.GetName())
	table.text("environment", p.GetEnvironment())
	table.text("condition", p.GetCondition())
	table.text("description", p.GetDescription())

	return table.Table
}
