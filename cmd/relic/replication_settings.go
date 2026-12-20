package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func replicationCmd(g *globals) *cobra.Command {
	return group("replication", "Copy a repository to or from another server: create, change and run replications", "",
		replicationCommands.createCmd(g),
		resourceListCmd(g, "replication", nil),
		resourceGetCmd(g, "replication", replicationDetails),
		replicationCommands.updateCmd(g),
		replicationRunCmd(g),
		resourceDeleteCmd(g, "replication", "The repository and the files already copied stay."),
	)
}

var replicationCommands = resourceCommands[*relicv1.Replication]{
	alias: "replication",
	create: commandText{
		short: "Replicate a repository",
		long: "Copies a local repository to or from a repository on another server, on a schedule. Push copies to the " +
			"target, pull copies from it, and federated keeps both alike.\n" +
			"With --username it asks for the password on a terminal; --password-stdin reads it from standard input.",
		example: "  relic replication create libs --target-url https://eu.example.com/libs --schedule @daily --username sync\n" +
			"  relic replication create libs --target-url https://eu.example.com/libs --schedule '0 3 * * *' --on-change",
	},
	update: commandText{
		short: "Change a replication",
		long: "Changes the settings you name and keeps the others. The stored password stays while --target-url keeps " +
			"its server; for another server, give the password again.",
		example: "  relic replication update libs --schedule '0 3 * * *'\n  relic replication update libs --disabled",
	},
	settings: func(s *settingFlags[*relicv1.Replication]) {
		s.text("target-url", "the repository's address on the other server", func(r *relicv1.Replication) *string {
			return &r.TargetUrl
		})
		s.choice(
			"direction",
			"push, pull or federated (default push)",
			func(r *relicv1.Replication) *relicv1.ReplicationDirection {
				return &r.Direction
			},
		)
		s.text("username", "the user name on the other server", func(r *relicv1.Replication) *string {
			return &r.Username
		})
		s.secret(
			"password-stdin",
			"read the password or token for the other server from standard input",
			func(r *relicv1.Replication) *string {
				return &r.Password
			},
		)
		s.text(
			"schedule",
			"when it runs: a cron expression such as '0 3 * * *', or @hourly or @daily",
			func(r *relicv1.Replication) *string {
				return &r.Schedule
			},
		)
		s.flag("on-change", "also push each change as it is made", func(r *relicv1.Replication) *bool {
			return &r.OnChange
		})
		s.flag("sync-deletes", "delete on the other side what is deleted here", func(r *relicv1.Replication) *bool {
			return &r.SyncDeletes
		})
		s.flag("sync-properties", "copy the files' properties too", func(r *relicv1.Replication) *bool {
			return &r.SyncProperties
		})
		s.text("path-prefix", "only paths that start with this", func(r *relicv1.Replication) *string {
			return &r.PathPrefix
		})
		s.number(
			"timeout-seconds",
			"how long one request may take; 0 for the default",
			func(r *relicv1.Replication) *int32 {
				return &r.TimeoutSeconds
			},
		)
		s.disabled("do not run the replication", func(r *relicv1.Replication) *bool {
			return &r.Enabled
		})
	},
	blank: func(repository string) *relicv1.Replication {
		return &relicv1.Replication{
			Repository: repository,
			Enabled:    true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.Replication) error {
		_ = cmd.MarkFlagRequired("target-url")
		_ = cmd.MarkFlagRequired("schedule")

		return func(r *relicv1.Replication) error {
			if r.GetUsername() == "" {
				return nil
			}

			return askSecret(cmd, "password-stdin", "Password of "+r.GetUsername()+": ", &r.Password)
		}
	},
	next: func(cmd *cobra.Command, _ *client, r *relicv1.Replication) error {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "\nRun it now:\n  relic replication run %s\n", r.GetRepository())

		return err
	},
}

func replicationDetails(m proto.Message) terminal.Table {
	r, _ := m.(*relicv1.Replication)
	table := newSettingsTable()

	table.text("repository", r.GetRepository())
	table.enabled(r.GetEnabled())
	table.text("target url", r.GetTargetUrl())
	table.choice("direction", r.GetDirection())
	table.text("username", r.GetUsername())
	table.flag("password stored", r.GetHasPassword())
	table.text("schedule", r.GetSchedule())
	table.flag("on change", r.GetOnChange())
	table.flag("sync deletes", r.GetSyncDeletes())
	table.flag("sync properties", r.GetSyncProperties())
	table.text("path prefix", r.GetPathPrefix())
	table.number("timeout seconds", int64(r.GetTimeoutSeconds()))
	table.text("last run", localTime(r.GetLastRun(), time.DateTime))
	table.choice("last status", r.GetLastStatus())
	table.text("last error", r.GetLastError())

	return table.Table
}
