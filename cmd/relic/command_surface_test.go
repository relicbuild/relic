package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const commandSurfaceFile = "testdata/command_surface.txt"

var addToSurface = flag.Bool("add-to-surface", false, "add new commands and flags to "+commandSurfaceFile)

// Scripts depend on every command, flag, default and YAML kind listed in testdata/command_surface.txt. New
// ones join the list with -add-to-surface; an entry that goes away breaks those scripts.
func TestCommandSurfaceKeepsWhatScriptsUse(t *testing.T) {
	t.Parallel()

	content, err := os.ReadFile(commandSurfaceFile)
	if err != nil {
		t.Fatal(err)
	}

	listed := map[string]bool{}
	for line := range strings.Lines(string(content)) {
		listed[strings.TrimSpace(line)] = true
	}

	current := commandSurface()

	for _, entry := range slices.Sorted(maps.Keys(listed)) {
		if !current[entry] {
			t.Errorf("gone: %s", entry)
		}
	}

	var added []string

	for _, entry := range slices.Sorted(maps.Keys(current)) {
		if !listed[entry] {
			added = append(added, entry)
		}
	}

	if len(added) == 0 {
		return
	}

	if !*addToSurface {
		t.Fatalf(
			"%d new entries, such as %q: run go test ./cmd/relic -run %s -add-to-surface",
			len(added),
			added[0],
			t.Name(),
		)
	}

	maps.Copy(listed, current)

	sorted := strings.Join(slices.Sorted(maps.Keys(listed)), "\n") + "\n"
	if err := os.WriteFile(commandSurfaceFile, []byte(sorted), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commandSurface() map[string]bool {
	surface := map[string]bool{}
	home, _ := os.UserHomeDir()

	var walk func(*cobra.Command)

	walk = func(c *cobra.Command) {
		surface["command "+c.CommandPath()] = true

		c.Flags().VisitAll(func(f *pflag.Flag) {
			name := c.CommandPath() + " --" + f.Name
			surface["flag "+name+" "+f.Value.Type()] = true

			if home == "" || !strings.HasPrefix(f.DefValue, home) {
				surface[fmt.Sprintf("default %s %q", name, f.DefValue)] = true
			}

			if f.Shorthand != "" {
				surface["shorthand "+name+" -"+f.Shorthand] = true
			}

			if f.Annotations[cobra.BashCompOneRequiredFlag] == nil {
				surface["optional "+name] = true
			}
		})

		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(newRootCmd(func(string) string {
		return ""
	}))

	for _, k := range kinds {
		surface["kind "+k.name+" name field "+k.nameField] = true

		for _, alias := range k.aliases {
			surface["kind "+k.name+" alias "+alias] = true
		}

		for _, column := range k.columns {
			surface["kind "+k.name+" column "+column] = true
		}
	}

	return surface
}
