package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/events"
	"relic/internal/platform/terminal"
)

func webhookCmd(g *globals) *cobra.Command {
	return group(
		"webhook",
		"Send Relic's events to other services: create, change and test webhooks, list deliveries",
		"",
		webhookCommands.createCmd(g),
		resourceListCmd(g, "webhook", nil),
		resourceGetCmd(g, "webhook", webhookDetails),
		webhookCommands.updateCmd(g),
		webhookDeliveriesCmd(g),
		webhookPingCmd(g),
		resourceDeleteCmd(g, "webhook", "Their delivery history goes too."),
	)
}

var webhookCommands = resourceCommands[*relicv1.Webhook]{
	alias: "webhook",
	create: commandText{
		short: "Create a webhook",
		long: "Creates a webhook: Relic posts each event you name to its URL. --format slack posts to a Slack incoming " +
			"webhook. --secret-stdin reads a secret that signs the deliveries.\n" +
			"Events: " + strings.Join(
			events.Types,
			", ",
		) + ", or * for all.",
		example: "  relic webhook create ci --url https://ci.example.com/hooks/relic --events artifact.deployed\n" +
			"  relic webhook create chat --url https://hooks.slack.example.com/T0/B0 --format slack --events '*'",
	},
	update: commandText{
		short: "Change a webhook",
		long: "Changes the settings you name and keeps the others, and the secret. --events replaces the whole list.\n" +
			"Events: " + strings.Join(
			events.Types,
			", ",
		) + ", or * for all.",
		example: "  relic webhook update ci --events artifact.deployed,release.promoted\n" +
			"  relic webhook update ci --disabled",
	},
	settings: func(s *settingFlags[*relicv1.Webhook]) {
		s.text("url", "where the events go", func(w *relicv1.Webhook) *string {
			return &w.Url
		})
		s.list("events", "the events to send, or * for all", func(w *relicv1.Webhook) *[]string {
			return &w.Events
		})
		s.choice("format", "json or slack (default json)", func(w *relicv1.Webhook) *relicv1.WebhookFormat {
			return &w.Format
		})
		s.secret(
			"secret-stdin",
			"read the secret that signs deliveries from standard input",
			func(w *relicv1.Webhook) *string {
				return &w.Secret
			},
		)
		s.text("description", "what the webhook is for", func(w *relicv1.Webhook) *string {
			return &w.Description
		})
		s.disabled("send nothing", func(w *relicv1.Webhook) *bool {
			return &w.Enabled
		})
		_ = s.cmd.RegisterFlagCompletionFunc(
			"events",
			cobra.FixedCompletions(append([]string{
				"*",
			}, events.Types...), cobra.ShellCompDirectiveNoFileComp),
		)
	},
	blank: func(name string) *relicv1.Webhook {
		return &relicv1.Webhook{
			Name:    name,
			Enabled: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.Webhook) error {
		_ = cmd.MarkFlagRequired("url")
		_ = cmd.MarkFlagRequired("events")

		return nothingToComplete
	},
	next: func(cmd *cobra.Command, _ *client, w *relicv1.Webhook) error {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "\nSend it a test event:\n  relic webhook ping %s\n", w.GetName())

		return err
	},
}

func webhookDetails(m proto.Message) terminal.Table {
	w, _ := m.(*relicv1.Webhook)
	table := newSettingsTable()

	table.text("name", w.GetName())
	table.enabled(w.GetEnabled())
	table.text("url", w.GetUrl())
	table.list("events", w.GetEvents())
	table.choice("format", w.GetFormat())
	table.text("description", w.GetDescription())
	table.flag("signed", w.GetHasSecret())

	return table.Table
}
