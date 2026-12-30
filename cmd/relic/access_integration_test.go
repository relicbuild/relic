//go:build integration

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type cliRunner struct {
	t      *testing.T
	config string
}

func (r cliRunner) succeeds(stdin string, args ...string) string {
	r.t.Helper()

	out, err := relic(r.t, r.config, stdin, args...)
	if err != nil {
		r.t.Fatalf("relic %s: %v", strings.Join(args, " "), err)
	}

	return out
}

func (r cliRunner) fails(want, stdin string, args ...string) {
	r.t.Helper()

	if _, err := relic(r.t, r.config, stdin, args...); err == nil || !strings.Contains(err.Error(), want) {
		r.t.Errorf("relic %s = %v, want an error with %q", strings.Join(args, " "), err, want)
	}
}

func (r cliRunner) holds(text string, parts ...string) {
	r.t.Helper()

	for _, part := range parts {
		if !strings.Contains(text, part) {
			r.t.Errorf("output lacks %q:\n%s", part, text)
		}
	}
}

func (r cliRunner) lacks(text string, parts ...string) {
	r.t.Helper()

	for _, part := range parts {
		if strings.Contains(text, part) {
			r.t.Errorf("output has %q:\n%s", part, text)
		}
	}
}

func (r cliRunner) signIn(user, password string) cliRunner {
	r.t.Helper()

	server := ""

	for _, word := range strings.Fields(r.succeeds("", "auth", "context", "show", "-o", "yaml")) {
		if strings.HasPrefix(word, "http://") {
			server = word
		}
	}

	other := cliRunner{
		t:      r.t,
		config: filepath.Join(r.t.TempDir(), "config.yaml"),
	}
	other.succeeds(password+"\n", "auth", "login", server, "--user", user, "--password-stdin")

	return other
}

func TestUserCommands(t *testing.T) {
	t.Parallel()

	config, _ := adminCLI(t)
	admin := cliRunner{
		t:      t,
		config: config,
	}

	admin.holds(
		admin.succeeds(
			"Alice-pass-1\n", "user", "create", "alice", "--email", "alice@example.com", "--password-stdin",
		),
		"Created alice", "relic permission create", "--users alice",
	)
	admin.fails("user alice already exists", "Other-pass-1\n", "user", "create", "alice", "--password-stdin")
	admin.fails("at least 8 characters", "short\n", "user", "create", "bob", "--password-stdin")
	admin.fails("use --password-stdin", "", "user", "create", "bob")
	admin.signIn("alice", "Alice-pass-1")

	admin.holds(admin.succeeds("", "user", "list"), "alice", "alice@example.com", "admin")

	admin.succeeds("", "group", "create", "developers")
	admin.succeeds("", "group", "create", "testers")
	admin.succeeds("", "user", "update", "alice", "--groups", "developers,testers")
	admin.holds(admin.succeeds("", "user", "get", "alice"), "developers, testers", "alice@example.com", "internal")

	admin.succeeds("", "user", "update", "alice", "--viewer")
	admin.holds(admin.succeeds("", "user", "get", "alice"), "viewer", "developers, testers")
	admin.succeeds("", "user", "update", "alice", "--viewer=false", "--groups", "")
	admin.lacks(admin.succeeds("", "user", "get", "alice"), "viewer", "developers", "testers")
	admin.fails("nothing to change", "", "user", "update", "alice")

	admin.succeeds("Alice-pass-2\n", "user", "password", "alice", "--password-stdin")
	admin.signIn("alice", "Alice-pass-2")
	admin.holds(admin.succeeds("", "user", "get", "alice"), "alice@example.com")

	alice := admin.signIn("alice", "Alice-pass-2")
	alice.fails("permission_denied", "Mallory-pass-1\n", "user", "create", "mallory", "--password-stdin")

	admin.succeeds("", "user", "update", "alice", "--disabled")
	alice.fails("unauthenticated", "", "repository", "list")
	admin.holds(admin.succeeds("", "user", "get", "alice"), "disabled")

	admin.fails("pass --yes", "", "user", "delete", "alice")
	admin.succeeds("n\n", "user", "delete", "alice")
	admin.fails("nothing was deleted", "", "user", "delete", "alice", "nobody", "--yes")
	admin.holds(admin.succeeds("y\n", "user", "delete", "alice"), "alice", "deleted")
	admin.fails("not_found", "", "user", "get", "alice")
	admin.succeeds("", "user", "delete", "alice", "--ignore-not-found", "--yes")
}

func TestGroupCommands(t *testing.T) {
	t.Parallel()

	config, _ := adminCLI(t)
	admin := cliRunner{
		t:      t,
		config: config,
	}

	for _, name := range []string{
		"alice",
		"bob",
	} {
		admin.succeeds("User-pass-1\n", "user", "create", name, "--password-stdin")
	}

	admin.succeeds("", "group", "create", "developers", "--description", "Everyone who builds", "--members", "alice")
	admin.fails("group developers already exists", "", "group", "create", "developers")

	admin.succeeds("", "group", "member-add", "developers", "bob", "alice")
	admin.holds(admin.succeeds("", "group", "get", "developers"), "alice, bob", "Everyone who builds")
	admin.fails("get ghost", "", "group", "member-add", "developers", "ghost")

	admin.succeeds("", "group", "member-remove", "developers", "alice")
	admin.lacks(admin.succeeds("", "group", "get", "developers"), "alice")
	admin.fails("alice is not in developers", "", "group", "member-remove", "developers", "alice")

	admin.succeeds("", "group", "update", "developers", "--members", "")

	var changes sync.WaitGroup

	for _, args := range [][]string{
		{
			"group",
			"member-add",
			"developers",
			"alice",
		},
		{
			"group",
			"member-add",
			"developers",
			"bob",
		},
		{
			"user",
			"update",
			"alice",
			"--email",
			"alice@example.com",
		},
	} {
		changes.Go(func() {
			if _, err := relic(t, config, "", args...); err != nil {
				t.Errorf("relic %s: %v", strings.Join(args, " "), err)
			}
		})
	}

	changes.Wait()
	admin.holds(admin.succeeds("", "group", "get", "developers"), "alice, bob", "Everyone who builds")
	admin.holds(admin.succeeds("", "user", "get", "alice"), "alice@example.com", "developers")
	admin.succeeds("", "group", "member-remove", "developers", "alice")

	admin.succeeds("", "group", "update", "developers", "--default-for-new-users")
	admin.holds(admin.succeeds("", "group", "get", "developers"), "default for new users", "Everyone who builds", "bob")
	admin.lacks(
		admin.succeeds("User-pass-1\n", "user", "create", "carol", "--password-stdin"),
		"relic permission create",
	)
	admin.holds(admin.succeeds("", "user", "get", "carol"), "developers")
	admin.holds(admin.succeeds("", "group", "list"), "developers")

	admin.succeeds("", "group", "delete", "developers", "--yes")
	admin.lacks(admin.succeeds("", "user", "get", "carol"), "developers")
}

func TestPermissionCommands(t *testing.T) {
	t.Parallel()

	config, dir := adminCLI(t, "libs", "private")
	admin := cliRunner{
		t:      t,
		config: config,
	}

	put(t, config, dir, "libs/a.txt", "content")
	admin.succeeds("Alice-pass-1\n", "user", "create", "alice", "--password-stdin")
	admin.succeeds("", "group", "create", "developers")

	alice := admin.signIn("alice", "Alice-pass-1")
	alice.lacks(alice.succeeds("", "repository", "list"), "libs")

	admin.fails("say which repositories", "", "permission", "create", "libs-users", "--users", "alice")
	admin.fails(
		"get nothere",
		"",
		"permission",
		"create",
		"libs-users",
		"--users",
		"alice",
		"--repositories",
		"nothere",
	)
	admin.fails(
		`unknown value "fly"`,
		"", "permission", "create", "libs-users", "--users", "alice", "--repositories", "libs", "--actions", "fly",
	)
	admin.fails("ghost", "", "permission", "create", "libs-users", "--users", "ghost", "--repositories", "libs")
	admin.holds(
		admin.succeeds("", "permission", "create", "libs-users", "--users", "alice", "--repositories", "libs"),
		"libs-users", "alice", "read",
	)
	admin.fails(
		"permission libs-users already exists",
		"", "permission", "create", "libs-users", "--users", "alice", "--repositories", "private",
	)

	repositories := alice.succeeds("", "repository", "list")
	alice.holds(repositories, "libs")
	alice.lacks(repositories, "private")

	upload := func() error {
		_, err := relic(t, alice.config, "", "artifact", "upload", filepath.Join(dir, "a.txt"), "libs/b.txt")

		return err
	}

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := upload(); err == nil {
		t.Error("alice uploaded with read access only")
	}

	admin.holds(
		admin.succeeds("", "permission", "grant", "libs-users", "--users", "alice", "--actions", "write"),
		"read, write",
	)

	if err := upload(); err != nil {
		t.Errorf("upload with write access: %v", err)
	}

	admin.holds(
		admin.succeeds("", "permission", "grant", "libs-users", "--groups", "developers"),
		"group developers", "alice", "read, write",
	)

	admin.holds(
		admin.succeeds("", "permission", "update", "libs-users", "--include", "com/**", "--exclude", "com/secret/**"),
		"com/** except com/secret/**", "libs",
	)
	admin.holds(
		admin.succeeds("", "permission", "update", "libs-users", "--repositories", "libs,private", "--include", ""),
		"libs, private", "all except com/secret/**",
	)
	admin.fails("nothing to change", "", "permission", "update", "libs-users")

	admin.fails("has no build rule", "", "permission", "grant", "libs-users", "--users", "alice", "--resource", "build")
	admin.succeeds("", "permission", "update", "libs-users", "--resource", "build", "--include", "app/**")
	admin.holds(
		admin.succeeds("", "permission", "grant", "libs-users", "--users", "alice", "--resource", "build"),
		"builds in all repositories", "app/**",
	)

	written := admin.succeeds("", "permission", "get", "libs-users", "-o", "yaml")
	admin.holds(admin.succeeds(written, "apply", "-f", "-"), "unchanged")

	admin.lacks(
		admin.succeeds("", "permission", "revoke", "libs-users", "--users", "alice", "--actions", "write"),
		"write",
	)
	admin.fails(
		"gives alice nothing to revoke",
		"", "permission", "revoke", "libs-users", "--users", "alice", "--actions", "write",
	)
	admin.lacks(admin.succeeds("", "permission", "revoke", "libs-users", "--users", "alice"), "alice")
	admin.fails("gives alice nothing to revoke", "", "permission", "revoke", "libs-users", "--users", "alice")
	alice.lacks(alice.succeeds("", "repository", "list"), "libs")

	admin.holds(
		admin.succeeds("", "permission", "create", "readers", "--sets", "all", "--users", "alice"),
		"all repositories",
	)
	alice.holds(alice.succeeds("", "repository", "list"), "libs", "private")
	admin.holds(admin.succeeds("", "permission", "list"), "libs-users", "readers")

	admin.lacks(
		admin.succeeds("", "permission", "update", "readers", "--repositories", "libs"),
		"all repositories",
	)

	repositories = alice.succeeds("", "repository", "list")
	alice.holds(repositories, "libs")
	alice.lacks(repositories, "private")

	admin.succeeds("", "permission", "delete", "readers", "--yes")
	alice.lacks(alice.succeeds("", "repository", "list"), "libs")
}

func TestProjectsAreManagedWithCommands(t *testing.T) {
	t.Parallel()

	config, _ := adminCLI(t)
	admin := cliRunner{
		t:      t,
		config: config,
	}

	admin.succeeds("Alice-pass-1\n", "user", "create", "alice", "--password-stdin")
	admin.succeeds("", "project", "create", "acme", "--name", "Acme", "--max-storage", "1GiB")
	admin.fails("project acme already exists", "", "project", "create", "acme")
	admin.fails("is not a size", "", "project", "create", "other", "--max-storage", "big")
	admin.succeeds("", "project", "member-add", "acme", "alice", "--role", "admin")
	admin.succeeds(
		"", "repository", "create", "acme-libs", "--format", "maven", "--local", "--project", "acme",
	)
	admin.succeeds("", "project", "update", "acme", "--max-storage", "2GiB")
	admin.holds(
		admin.succeeds("", "project", "get", "acme"),
		"Acme", "alice (admin)", "acme-libs", "2GiB",
	)
	admin.holds(admin.succeeds("", "project", "list"), "acme", "│ KEY ", "│ NAME ")
	admin.fails("acme", "", "project", "delete", "acme", "--yes")
	admin.succeeds("", "repository", "delete", "acme-libs", "--yes")
	admin.succeeds("", "project", "delete", "acme", "--yes")
	admin.fails("not_found", "", "project", "get", "acme")
}
