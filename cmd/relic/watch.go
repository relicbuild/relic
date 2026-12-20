package main

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func watchCmd(g *globals) *cobra.Command {
	return group("watch", "Apply policies to repositories and builds: create and change watches", "",
		watchCommands.createCmd(g),
		resourceListCmd(g, "watch", nil),
		resourceGetCmd(g, "watch", watchDetails),
		watchCommands.updateCmd(g),
		resourceDeleteCmd(g, "watch", "Its policies no longer apply to what it covers."),
	)
}

const (
	scopeRepository = relicv1.WatchScopeKind_WATCH_SCOPE_KIND_REPOSITORY
	scopeBuild      = relicv1.WatchScopeKind_WATCH_SCOPE_KIND_BUILD
)

var watchCommands = resourceCommands[*relicv1.Watch]{
	alias: "watch",
	create: commandText{
		short: "Create a watch",
		long: "Creates a watch, which applies policies to the repositories and builds it covers. Relic Scan raises a " +
			"violation for each match, and the policies' rules block downloads or fail builds.",
		example: "  relic security watch create production --policies baseline --repositories libs-release\n" +
			"  relic security watch create everything --policies baseline --all-repositories --all-builds",
	},
	update: commandText{
		short: "Change a watch",
		long: "Changes the settings you name and keeps the others. --policies, --repositories and --builds replace the " +
			"whole list.",
		example: "  relic security watch update production --policies baseline,licenses\n" +
			"  relic security watch update production --all-repositories",
	},
	settings: func(s *settingFlags[*relicv1.Watch]) {
		s.list("policies", "the policies it applies", func(w *relicv1.Watch) *[]string {
			return &w.Policies
		})
		scopeFlags(s, scopeRepository, "repositories")
		scopeFlags(s, scopeBuild, "builds")
		s.text("description", "what the watch is for", func(w *relicv1.Watch) *string {
			return &w.Description
		})
		s.disabled("do not apply the policies", func(w *relicv1.Watch) *bool {
			return &w.Active
		})
	},
	blank: func(name string) *relicv1.Watch {
		return &relicv1.Watch{
			Name:   name,
			Active: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.Watch) error {
		_ = cmd.MarkFlagRequired("policies")
		cmd.MarkFlagsOneRequired("repositories", "all-repositories", "builds", "all-builds")

		return nothingToComplete
	},
}

// scopeFlags registers the flags that choose what of one kind the watch covers.
func scopeFlags(s *settingFlags[*relicv1.Watch], kind relicv1.WatchScopeKind, plural string) {
	names := s.cmd.Flags().StringSlice(plural, nil, "the "+plural+" it covers")
	all := s.cmd.Flags().Bool("all-"+plural, false, "cover all "+plural)

	s.cmd.MarkFlagsMutuallyExclusive(plural, "all-"+plural)
	s.add(plural, func(w *relicv1.Watch) error {
		setScope(w, &relicv1.WatchScope{
			Kind:  kind,
			Names: *names,
		})

		return nil
	})
	s.add("all-"+plural, func(w *relicv1.Watch) error {
		if !*all {
			w.Scopes = slices.DeleteFunc(w.GetScopes(), func(stored *relicv1.WatchScope) bool {
				return stored.GetKind() == kind && stored.GetAll()
			})

			return nil
		}

		setScope(w, &relicv1.WatchScope{
			Kind: kind,
			All:  true,
		})

		return nil
	})
}

// setScope replaces what the watch covers of the scope's kind; a scope that covers nothing only removes it.
func setScope(w *relicv1.Watch, scope *relicv1.WatchScope) {
	w.Scopes = slices.DeleteFunc(w.GetScopes(), func(stored *relicv1.WatchScope) bool {
		return stored.GetKind() == scope.GetKind()
	})

	if scope.GetAll() || len(scope.GetNames()) > 0 {
		w.Scopes = append(w.Scopes, scope)
	}
}

func watchDetails(m proto.Message) terminal.Table {
	w, _ := m.(*relicv1.Watch)
	table := newSettingsTable()

	table.text("name", w.GetName())
	table.enabled(w.GetActive())
	table.text("description", w.GetDescription())
	table.list("policies", w.GetPolicies())

	for _, scope := range w.GetScopes() {
		covered := strings.Join(scope.GetNames(), ", ")
		if scope.GetAll() {
			covered = "all"
		}

		name := "repositories"
		if scope.GetKind() == scopeBuild {
			name = "builds"
		}

		table.text(name, covered)
	}

	return table.Table
}
