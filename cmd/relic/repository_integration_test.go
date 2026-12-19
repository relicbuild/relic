//go:build integration

package main

import (
	"strings"
	"testing"
)

func TestRepositoryCommands(t *testing.T) {
	t.Parallel()

	config, dir := adminCLI(t)
	succeeds := func(stdin string, args ...string) string {
		t.Helper()

		out, err := relic(t, config, stdin, args...)
		if err != nil {
			t.Fatalf("relic %s: %v", strings.Join(args, " "), err)
		}

		return out
	}
	fails := func(want, stdin string, args ...string) {
		t.Helper()

		if _, err := relic(t, config, stdin, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("relic %s = %v, want an error with %q", strings.Join(args, " "), err, want)
		}
	}
	holds := func(text string, parts ...string) {
		t.Helper()

		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("output lacks %q:\n%s", part, text)
			}
		}
	}

	holds(
		succeeds("", "repository", "create", "npm", "--max-storage", "1GiB"),
		"npm-local", "npm-remote", "relic package setup npm npm --write",
	)
	fails("npm-local already exists; nothing was created", "", "repository", "create", "npm")

	holds(succeeds("", "repository", "list"), "npm-local", "npm-remote")

	if out := succeeds(
		"",
		"repository",
		"list",
		"--class",
		"remote",
		"--format",
		"npm",
	); strings.Contains(
		out,
		"npm-local",
	) {
		t.Errorf("remote repositories = %s", out)
	}

	holds(succeeds("", "repository", "get", "npm"), "virtual", "npm-local, npm-remote", "deploy to")

	holds(
		succeeds("", "repository", "update", "npm-remote", "--description", "from npmjs", "--cooldown-days", "7"),
		"Updated npm-remote",
	)
	succeeds("s3cret\n", "repository", "update", "npm-remote", "--username", "bot", "--password-stdin")
	holds(
		succeeds("", "repository", "get", "npm-remote"),
		"from npmjs", "cooldown days", "bot", "https://registry.npmjs.org",
	)

	succeeds("", "repository", "update", "npm-local", "--immutable")
	holds(succeeds("", "repository", "get", "npm-local"), "immutable", "1GiB")
	succeeds("", "repository", "update", "npm-local", "--immutable=false", "--max-storage", "0")

	if out := succeeds("", "repository", "get", "npm-local"); strings.Contains(out, "immutable") ||
		strings.Contains(out, "max storage") {
		t.Errorf("cleared settings are still there:\n%s", out)
	}

	fails("nothing to change", "", "repository", "update", "npm-local")
	fails("--members is for virtual repositories", "", "repository", "update", "npm-local", "--members", "npm")

	holds(succeeds(succeeds("", "repository", "get", "npm", "-o", "yaml"), "apply", "-f", "-"), "unchanged")

	succeeds("", "repository", "create", "files", "--format", "generic", "--local")
	put(t, config, dir, "files/a.txt", "content")
	fails("pass --yes", "", "repository", "delete", "files")
	succeeds("n\n", "repository", "delete", "files")
	holds(succeeds("", "artifact", "search", "a.txt"), "a.txt")
	fails("nothing was deleted", "", "repository", "delete", "files", "no-such-repository", "--yes")
	holds(succeeds("y\n", "repository", "delete", "files"), "deleted")
	fails("not_found", "", "repository", "get", "files")
	succeeds("", "repository", "delete", "files", "--ignore-not-found", "--yes")

	succeeds("", "repository", "delete", "npm-remote", "--yes")

	if out := succeeds("", "repository", "get", "npm"); strings.Contains(out, "npm-remote") {
		t.Errorf("the virtual repository kept a deleted member:\n%s", out)
	}
}
