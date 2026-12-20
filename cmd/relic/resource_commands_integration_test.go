//go:build integration

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newAdminCLI(t *testing.T) cliRunner {
	t.Helper()

	config, _ := adminCLI(t)

	return cliRunner{
		t:      t,
		config: config,
	}
}

func (r cliRunner) run(line string) string {
	r.t.Helper()

	return r.succeeds("", strings.Fields(line)...)
}

func (r cliRunner) refuses(want, line string) {
	r.t.Helper()
	r.fails(want, "", strings.Fields(line)...)
}

// Every kind has the same five commands, and an update keeps what it does not name.
func TestEveryKindHasItsCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	admin.run("repository create libs --format generic --local")
	admin.run("group create team")
	admin.succeeds("Robot-pass-1\n", "user", "create", "ci", "--password-stdin", "--groups", "team")

	tests := []struct {
		command, name         string
		create, update        []string
		created, kept, change string
	}{
		{
			command: "cleanup",
			name:    "old",
			create:  strings.Fields("--repositories libs --path org/* --older-than-days 90 --keep-latest 3"),
			update:  strings.Fields("--older-than-days 0 --not-downloaded-days 14"),
			created: "older than days",
			kept:    "org/*",
			change:  "14",
		},
		{
			command: "replication",
			name:    "libs",
			create: strings.Fields("--target-url https://eu.example.com/libs --schedule @daily --sync-deletes " +
				"--direction pull"),
			update:  strings.Fields("--schedule @hourly --disabled"),
			created: "@daily",
			kept:    "pull",
			change:  "@hourly",
		},
		{
			command: "webhook",
			name:    "ci",
			create:  strings.Fields("--url https://ci.example.com/a --events artifact.deployed --description first"),
			update:  strings.Fields("--events * --format slack"),
			created: "artifact.deployed",
			kept:    "first",
			change:  "slack",
		},
		{
			command: "release gate",
			name:    "clean",
			create: []string{
				"--environment",
				"PROD",
				"--condition",
				"scan.critical == 0",
			},
			update: []string{
				"--condition",
				"signed",
			},
			created: "scan.critical == 0",
			kept:    "PROD",
			change:  "signed",
		},
		{
			command: "security policy",
			name:    "baseline",
			create:  strings.Fields("--malicious --block-download"),
			update:  strings.Fields("--description everywhere"),
			created: "malicious packages; block downloads",
			kept:    "malicious packages",
			change:  "everywhere",
		},
		{
			command: "ldap",
			name:    "corp",
			create: strings.Fields("--url ldaps://ldap.example.com/dc=example --search-filter uid={0} " +
				"--search-base ou=people --auto-create-users"),
			update:  strings.Fields("--search-base ou=staff"),
			created: "ou=people",
			kept:    "uid={0}",
			change:  "ou=staff",
		},
		{
			command: "workload-identity",
			name:    "github",
			create: strings.Fields("--issuer https://ci.example.com --audience relic --claim ref=main " +
				"--claim repository=acme/* --user ci --groups team"),
			update:  strings.Fields("--token-lifetime-minutes 15"),
			created: "ref=main, repository=acme/*: signs in as ci with the groups team",
			kept:    "repository=acme/*",
			change:  "15",
		},
	}

	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			admin := admin
			admin.t = t
			command := func(verb string, args ...string) []string {
				return append(append(strings.Fields(tt.command), verb, tt.name), args...)
			}

			admin.holds(admin.succeeds("", command("create", tt.create...)...), "Created "+tt.name)
			admin.fails(
				"already exists: change it with relic "+tt.command+" update",
				"",
				command("create", tt.create...)...)
			admin.holds(admin.succeeds("", command("get")...), tt.created, tt.kept)
			admin.holds(admin.run(tt.command+" list"), tt.name)

			admin.fails("nothing to change", "", command("update")...)
			admin.holds(admin.succeeds("", command("update", tt.update...)...), "Updated "+tt.name)
			admin.holds(admin.succeeds("", command("get")...), tt.kept, tt.change)
			admin.holds(admin.succeeds("", command("get", "-o", "yaml")...), "kind: ")

			admin.fails("pass --yes", "", command("delete")...)
			admin.holds(admin.succeeds("", command("delete", "--yes")...), "deleted")
			admin.fails("not_found", "", command("get")...)
			admin.succeeds("", command("delete", "--yes", "--ignore-not-found")...)
		})
	}
}

func TestCleanupAndReplicationCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	admin.run("repository create libs --format generic --local")

	admin.refuses("older-than-days", "cleanup create old --repositories libs")
	admin.refuses("does not exist", "cleanup create old --repositories gone --keep-latest 1")
	admin.run("cleanup create old --repositories libs --keep-latest 1 --disabled")
	admin.holds(admin.run("cleanup get old"), "enabled", "no")
	admin.run("cleanup preview old")
	admin.run("cleanup update old --disabled=false")
	admin.holds(admin.run("cleanup get old"), "yes")

	admin.refuses("target-url", "replication create libs --schedule @daily")
	admin.fails(
		"use --password-stdin",
		"",
		strings.Fields(
			"replication create libs --target-url https://eu.example.com/libs --schedule @daily --username sync",
		)...,
	)
	admin.succeeds("s3cret\n", strings.Fields("replication create libs --target-url https://eu.example.com/libs "+
		"--schedule @daily --username sync --password-stdin")...)
	admin.run("replication update libs --on-change")

	details := admin.run("replication get libs")
	admin.holds(details, "password stored", "on change", "sync")
	admin.lacks(details, "s3cret")
	admin.refuses("unknown value", "replication update libs --direction sideways")
}

func TestPolicyAndWatchCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	admin.run("repository create libs --format generic --local")

	admin.refuses("at least one of the flags", "security policy create empty --fail-build")
	admin.refuses("not a CVSS score", "security policy create scores --cvss-from 11")
	admin.holds(
		admin.run("security policy create baseline --rule malicious --malicious --block-download"),
		"relic security policy preview baseline", "relic security watch create",
	)
	admin.run("security policy rule-add baseline severe --cvss-from 9 --fail-build")
	admin.holds(admin.run("security policy get baseline"), "rule malicious", "rule severe", "CVSS 9 to 10; fail builds")
	admin.refuses("has a rule severe", "security policy rule-add baseline severe --secrets")

	admin.run("security policy rule-update baseline severe --cvss-from= --min-severity high --fail-build=false")

	details := admin.run("security policy get baseline")
	admin.holds(details, "high or above")
	admin.lacks(details, "CVSS", "fail builds")

	admin.refuses("has no rule gone", "security policy rule-remove baseline gone")
	admin.run("security policy rule-remove baseline severe")
	admin.refuses("is the only rule", "security policy rule-remove baseline malicious")

	admin.run("security policy create licenses --banned-licenses AGPL-3.0-only --allow-unknown=false")
	admin.holds(admin.run("security policy get licenses"), "license", "licenses AGPL-3.0-only; unknown licenses too")

	admin.holds(admin.run("security policy preview baseline licenses"), "0 violations")
	admin.refuses("name a policy", "security policy preview")
	admin.refuses("not found", "security policy preview gone")

	admin.refuses("policies", "security watch create production --repositories libs")
	admin.refuses("at least one of the flags", "security watch create production --policies baseline")
	admin.run("security watch create production --policies baseline --repositories libs --all-builds")
	admin.holds(admin.run("security watch get production"), "repositories", "libs", "builds", "all")

	admin.run("security watch update production --all-repositories --policies baseline,licenses")

	details = admin.run("security watch get production")
	admin.holds(details, "baseline, licenses", "builds")
	admin.lacks(details, "libs")

	admin.run("security watch update production --repositories libs")
	admin.run("security watch update production --all-repositories=false")
	admin.holds(admin.run("security watch get production"), "libs")
	admin.run("security watch update production --all-repositories")

	admin.run("security watch update production --all-builds=false --disabled")

	details = admin.run("security watch get production")
	admin.holds(details, "repositories", "no")
	admin.lacks(details, "builds")
	admin.run("security watch delete production --yes")
}

func TestIgnoreRuleCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)

	admin.refuses("at least one of the flags", "security ignore-rule create --notes none")

	created := admin.run(
		"security ignore-rule create --cve CVE-2020-8203 --build app/7 --notes unused --expires-days 30",
	)
	id := strings.Fields(created)[3]

	admin.refuses("<name>/* is every run", "security ignore-rule create --cve CVE-2020-8203 --build app")
	admin.refuses("use 1 or more", "security ignore-rule create --cve CVE-2020-8203 --expires-days 0")
	admin.run("security ignore-rule create --cve CVE-2020-8204 --build acme/app/*")
	admin.holds(admin.run("security ignore-rule list"), "build:acme/app")
	admin.lacks(admin.run("security ignore-rule list"), "acme/app/*")

	admin.holds(admin.run("security ignore-rule list"), id, "CVE-2020-8203", "build:app/7", "unused")
	admin.refuses("not found", "security ignore-rule delete gone --yes")
	admin.run("security ignore-rule delete " + id + " --yes")
	admin.lacks(admin.run("security ignore-rule list"), id)
}

func TestIdentityProviderCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	oidc := strings.Fields("sso create corp --issuer https://login.example.com --client-id relic --auto-create-users")

	admin.refuses("at least one of the flags", "sso create corp --display-name Corp")
	admin.fails("use --client-secret-stdin", "", oidc...)
	admin.holds(
		admin.succeeds("s3cret\n", append(oidc, "--client-secret-stdin")...),
		"this redirect URI", "/api/v1/sso/corp/callback",
	)
	admin.run("sso update corp --client-id relic-2")

	details := admin.run("sso get corp")
	admin.holds(details, "relic-2", "https://login.example.com", "auto-create users")
	admin.lacks(details, "s3cret")
	admin.refuses(
		"--metadata-url: is for a provider with the other protocol",
		"sso update corp --metadata-url https://x.example.com/m",
	)

	admin.run("sso create public --issuer https://login.example.com --client-id relic --no-client-secret")
	admin.holds(admin.run("sso get public"), "https://login.example.com")

	metadata := filepath.Join(t.TempDir(), "metadata.xml")
	if err := os.WriteFile(metadata, []byte("<EntityDescriptor/>"), 0o600); err != nil {
		t.Fatal(err)
	}

	admin.holds(admin.run("sso create partner --metadata-file "+metadata), "/api/v1/sso/partner/metadata")
	admin.holds(admin.run("sso get partner"), "metadata from a file")
	admin.run("sso update partner --metadata-url https://login.example.com/metadata")

	details = admin.run("sso get partner")
	admin.holds(details, "https://login.example.com/metadata")
	admin.lacks(details, "metadata from a file")
	admin.refuses(
		"--issuer: is for a provider with the other protocol",
		"sso update partner --issuer https://x.example.com",
	)
	admin.holds(admin.run("sso delete corp partner --yes"), "corp", "partner")
}

func TestLdapCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	manager := strings.Fields(
		"ldap create corp --url ldap://127.0.0.1:1/dc=example --search-filter uid={0} --manager-dn cn=relic",
	)

	admin.refuses("at least one of the flags", "ldap create corp --url ldap://127.0.0.1:1/dc=example")
	admin.fails("use --manager-password-stdin", "", manager...)
	admin.succeeds("s3cret\n", append(manager, "--manager-password-stdin")...)

	details := admin.run("ldap get corp")
	admin.holds(details, "search subtree", "mail", "manager password stored")
	admin.lacks(details, "s3cret")

	admin.fails("", "wrong\n", "ldap", "test", "corp", "alice", "--password-stdin")

	admin.refuses("ldap-server", "ldap group-mapping create corp-groups")
	admin.run("ldap group-mapping create corp-groups --ldap-server corp --base-dn ou=groups")
	admin.run("ldap group-mapping update corp-groups --strategy dynamic")

	mapping := admin.run("ldap group-mapping get corp-groups")
	admin.holds(mapping, "memberOf", "cn")
	admin.lacks(mapping, "uniqueMember")
	admin.run("ldap group-mapping update corp-groups --strategy hierarchy")

	mapping = admin.run("ldap group-mapping get corp-groups")
	admin.holds(mapping, "ou")
	admin.lacks(mapping, "memberOf")
	admin.run("ldap group-mapping update corp-groups --strategy dynamic --member-attribute member")
	admin.run("ldap group-mapping update corp-groups --strategy static")
	admin.holds(admin.run("ldap group-mapping get corp-groups"), "member ")
	admin.run("ldap group-mapping update corp-groups --strategy dynamic")
	admin.holds(admin.run("ldap group-mapping get corp-groups"), "dynamic", "ou=groups", "cn", "subtree")
	admin.holds(admin.run("ldap group-mapping list"), "corp-groups")
	admin.run("ldap group-mapping create corp-own --ldap-server corp --strategy dynamic")
	admin.holds(admin.run("ldap group-mapping get corp-own"), "memberOf")
	admin.run("ldap group-mapping create corp-units --ldap-server corp --strategy hierarchy")
	admin.holds(admin.run("ldap group-mapping get corp-units"), "ou")
	admin.run("ldap group-mapping delete corp-groups corp-own corp-units --yes")
	admin.run("ldap delete corp --yes")
}

func TestWorkloadRuleCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	create := "workload-identity create github --issuer https://ci.example.com --audience relic --user admin"

	admin.refuses("claim", create)
	admin.refuses("write it as <name>=<value>", create+" --claim main")
	admin.refuses("given twice", create+" --claim ref=a --claim ref=b")
	admin.run(create + " --claim ref=main")
	admin.refuses("only rule", "workload-identity rule-remove github 1")
	admin.run("workload-identity rule-add github --claim ref=docs --user admin")
	admin.holds(admin.run("workload-identity get github"), "rule 1", "ref=main", "rule 2", "ref=docs")
	admin.refuses("has 2 rules", "workload-identity rule-remove github 3")
	admin.refuses("is not the number of a rule", "workload-identity rule-remove github docs")
	admin.run("workload-identity rule-remove github 1")
	admin.lacks(admin.run("workload-identity get github"), "ref=main", "rule 2")
}

func TestTrashCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	admin.run("repository create libs --format generic --local")

	file := filepath.Join(t.TempDir(), "app.txt")
	if err := os.WriteFile(file, []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}

	discard := func(path string) {
		admin.run("artifact upload " + file + " libs/" + path)
		admin.run("artifact rm libs/" + path)
	}

	discard("org/app.txt")
	admin.holds(admin.run("trash list --repository libs"), "app.txt", "admin")
	admin.refuses("write it as <repository>/<path>", "trash restore libs/org/app.txt --to libs")
	admin.run("trash restore libs/org/app.txt --to libs/org/copy.txt")
	admin.holds(admin.run("artifact search copy.txt --repository libs"), "copy.txt")

	discard("org/b.txt")
	admin.refuses("is not in the trash", "trash delete libs/org/gone.txt --yes")
	admin.run("trash delete libs/org/b.txt --yes")
	admin.lacks(admin.run("trash list"), "b.txt")

	admin.run("artifact upload " + file + " libs/folder/one.txt")
	admin.run("artifact rm libs/folder")
	admin.refuses("nothing was deleted", "trash delete libs/folder libs/folder/gone.txt --yes")
	admin.run("trash delete libs/folder/gone.txt --yes --ignore-not-found")
	admin.run("trash delete libs/folder/one.txt --yes")
	admin.run("trash delete libs/folder/ libs/folder/ --yes")
	admin.lacks(admin.run("trash list"), "folder")

	discard("org/c.txt")
	admin.fails("pass --yes", "", "trash", "empty")
	admin.holds(admin.run("trash empty --yes"), "Emptied the trash")
	admin.refuses("the trash is empty", "trash empty --yes")
}

func TestRepositorySettingsHaveFlags(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)

	admin.run("repository create debian --environments PROD --signing-key debian-signing --notes ours " +
		"--architectures amd64,arm64 --index-url https://index.example.com --cache-period 2h --timeout 45s " +
		"--missed-retrieval-cache-period 0s --disable-cache")
	admin.holds(admin.run("repository get debian"), "amd64, arm64", "PROD", "debian-signing", "ours")
	admin.holds(
		admin.run("repository get debian-remote"),
		"https://index.example.com", "2h0m0s", "45s", "missed retrieval cache period", "0s", "disable cache",
	)
	admin.refuses("--timeout: -5s: use 0 or more", "repository update debian-remote --timeout=-5s")
	admin.refuses(
		"--cache-period: 500ms: use 0 or more, in steps of 1s",
		"repository update debian-remote --cache-period 500ms",
	)
	admin.run("repository create rpm --local --metadata-depth 2 --secondary-signing-key next")
	admin.run("repository update rpm --signing-key first")
	admin.holds(admin.run("repository get rpm"), "metadata depth", "2", "first", "next")
	admin.refuses("--architectures is for virtual repositories", "repository update rpm --architectures amd64")
}

func TestSigningKeyCommands(t *testing.T) {
	t.Parallel()

	admin := newAdminCLI(t)
	admin.refuses("not found", "signing-key get gone")
	admin.refuses("not found", "signing-key delete gone --yes")

	admin.run("repository create libs --format generic --local")

	file := filepath.Join(t.TempDir(), "app.txt")
	if err := os.WriteFile(file, []byte("app"), 0o600); err != nil {
		t.Fatal(err)
	}

	admin.run("artifact upload " + file + " libs/app.txt")
	admin.run("release create app 1.0 --file libs/app.txt")

	admin.holds(admin.run("signing-key list"), "release-bundles")
	admin.holds(admin.run("signing-key get release-bundles"), "PUBLIC KEY")
	admin.refuses("release-bundles", "signing-key delete release-bundles --yes")

	admin.run("repository create alpine-local --format alpine --local --signing-key alpine-signing")
	admin.run("package setup apk alpine-local --branch v3.21 --write --root " + t.TempDir())
	admin.holds(admin.run("signing-key list"), "alpine-signing")
	admin.refuses("alpine-local", "signing-key delete alpine-signing --yes")

	admin.run("repository update alpine-local --signing-key alpine-signing-2")
	admin.run("signing-key delete alpine-signing --yes")
	admin.refuses("not found", "signing-key get alpine-signing")
}
