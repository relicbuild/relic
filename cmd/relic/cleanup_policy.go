package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func cleanupCmd(g *globals) *cobra.Command {
	return group("cleanup", "Delete old files on a schedule: create, change, preview and run cleanup policies", "",
		cleanupCommands.createCmd(g),
		resourceListCmd(g, "cleanuppolicy", nil),
		resourceGetCmd(g, "cleanuppolicy", cleanupPolicyDetails),
		cleanupCommands.updateCmd(g),
		cleanupPreviewCmd(g),
		cleanupRunCmd(g),
		resourceDeleteCmd(g, "cleanuppolicy", "What they already moved stays in the trash."),
	)
}

var cleanupCommands = resourceCommands[*relicv1.CleanupPolicy]{
	alias: "cleanuppolicy",
	create: commandText{
		short: "Create a cleanup policy",
		long: "Creates a policy that moves old files of local repositories to the trash once a day. A file goes when " +
			"it meets every limit you set: --older-than-days, --not-downloaded-days and --keep-latest, which keeps " +
			"the newest versions whatever their age.\n" +
			"With --disabled it does not run until you preview it and turn it on with relic cleanup update " +
			"<name> --disabled=false.",
		example: "  relic cleanup create old-builds --repositories libs-snapshots --older-than-days 90\n" +
			"  relic cleanup create old-apps --repositories libs --path 'org/app/*' --keep-latest 10 --disabled",
	},
	update: commandText{
		short: "Change a cleanup policy",
		long: "Changes the settings you name and keeps the others. --repositories replaces the whole list; 0 removes " +
			"a limit.",
		example: "  relic cleanup update old-builds --older-than-days 30\n" +
			"  relic cleanup update old-builds --disabled",
	},
	settings: func(s *settingFlags[*relicv1.CleanupPolicy]) {
		s.list("repositories", "the local repositories it cleans", func(p *relicv1.CleanupPolicy) *[]string {
			return &p.Repositories
		})
		s.text("path", "only paths like this, such as org/app/* (default all)", func(p *relicv1.CleanupPolicy) *string {
			return &p.PathPattern
		})
		s.number(
			"older-than-days",
			"files created more than this many days ago",
			func(p *relicv1.CleanupPolicy) *int32 {
				return &p.OlderThanDays
			},
		)
		s.number(
			"not-downloaded-days",
			"files nobody downloaded for this many days",
			func(p *relicv1.CleanupPolicy) *int32 {
				return &p.NotDownloadedDays
			},
		)
		s.number("keep-latest", "keep this many of the newest versions", func(p *relicv1.CleanupPolicy) *int32 {
			return &p.KeepLatest
		})
		s.disabled("do not run the policy every day", func(p *relicv1.CleanupPolicy) *bool {
			return &p.Enabled
		})
	},
	blank: func(name string) *relicv1.CleanupPolicy {
		return &relicv1.CleanupPolicy{
			Name:    name,
			Enabled: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.CleanupPolicy) error {
		_ = cmd.MarkFlagRequired("repositories")
		cmd.MarkFlagsOneRequired("older-than-days", "not-downloaded-days", "keep-latest")

		return nothingToComplete
	},
	next: func(cmd *cobra.Command, _ *client, p *relicv1.CleanupPolicy) error {
		_, err := fmt.Fprintf(
			cmd.OutOrStdout(),
			"\nSee what it would move to the trash:\n  relic cleanup preview %s\n",
			p.GetName(),
		)

		return err
	},
}

func nothingToComplete[M any](M) error {
	return nil
}

func cleanupPolicyDetails(m proto.Message) terminal.Table {
	p, _ := m.(*relicv1.CleanupPolicy)
	table := newSettingsTable()

	table.text("name", p.GetName())
	table.enabled(p.GetEnabled())
	table.list("repositories", p.GetRepositories())
	table.text("path", p.GetPathPattern())
	table.number("older than days", int64(p.GetOlderThanDays()))
	table.number("not downloaded days", int64(p.GetNotDownloadedDays()))
	table.number("keep latest", int64(p.GetKeepLatest()))
	table.text("last run", localTime(p.GetLastRun(), time.DateTime))

	if p.GetLastRun() != nil {
		table.text("files moved by it", fmt.Sprint(p.GetLastMoved()))
	}

	table.text("last error", strings.TrimSpace(p.GetLastError()))

	return table.Table
}
