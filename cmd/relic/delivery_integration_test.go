//go:build integration

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func deliveryUsers(t *testing.T) (admin, developer, publisher cliRunner, jar string) {
	t.Helper()

	config, dir := adminCLI(t, "src", "prod")
	admin = cliRunner{
		t:      t,
		config: config,
	}

	for _, user := range []string{
		"developer",
		"publisher",
	} {
		admin.succeeds("Delivery-pass-1\n", "user", "create", user, "--password-stdin")
	}

	admin.succeeds("", "permission", "create", "all", "--repositories", "src,prod",
		"--users", "developer", "--actions", "read,write,annotate,delete")
	admin.succeeds("", "permission", "create", "add", "--repositories", "src,prod",
		"--users", "publisher", "--actions", "read,write,annotate")
	admin.succeeds("", "permission", "create", "builds", "--resource", "build", "--include", "app/**",
		"--users", "developer,publisher", "--actions", "read,write,annotate,delete")

	jar = filepath.Join(dir, "app.jar")
	if err := os.WriteFile(jar, []byte("jar"), 0o600); err != nil {
		t.Fatal(err)
	}

	return admin, admin.signIn("developer", "Delivery-pass-1"), admin.signIn("publisher", "Delivery-pass-1"), jar
}

func (r cliRunner) isRefused(want, path string) {
	r.t.Helper()

	if out, err := relic(r.t, r.config, "", "api", path); err == nil || !strings.Contains(out, want) {
		r.t.Errorf("relic api %s = %q %v, want a refusal with %q", path, out, err, want)
	}
}

func TestBuildPromotionThatCannotMoveAFileFails(t *testing.T) {
	t.Parallel()

	admin, developer, publisher, jar := deliveryUsers(t)

	developer.succeeds("", "artifact", "upload", jar, "src/1/app.jar", "--build", "app/1")
	developer.succeeds("", "build", "publish", "app", "1")

	out, err := relic(t, publisher.config, "", "build", "promote", "app", "1", "prod", "--status", "released")
	if err == nil || !strings.Contains(err.Error(), "nothing was promoted, 1 of 1 files cannot be") ||
		!hasTableRowWith(
			out,
			"error",
			"cannot promote src/1/app.jar: permission denied: moving needs delete permission",
		) ||
		strings.Contains(out, "app/1 promoted") {
		t.Errorf("promotion without delete permission = %q %v", out, err)
	}

	var exit exitCode

	out, err = relic(t, publisher.config, "", "build", "promote", "app", "1", "prod", "--dry-run")
	if !errors.As(err, &exit) || exit != 1 || !strings.Contains(out, "cannot promote src/1/app.jar") {
		t.Errorf("dry run without delete permission = %q %v, want the list and exit status 1", out, err)
	}

	publisher.fails("404", "", "artifact", "download", "prod/1/app.jar", "-o", "-")
	publisher.lacks(publisher.succeeds("", "build", "get", "app", "1"), "released")

	publisher.succeeds(
		"", "build", "promote", "app", "1", "prod", "--status", "released", "--comment", "tested", "--copy",
	)

	if out := developer.succeeds("", "build", "get", "app", "1"); !hasTableRowWith(
		out,
		"released",
		"prod",
		"publisher",
		"tested",
	) {
		t.Errorf("build get after the promotion = %q, want its status, repository, user and comment", out)
	}

	developer.holds(
		developer.succeeds("", "build", "get", "app", "1", "-o", "json"),
		`"status": "released"`, `"repository": "prod"`, `"user": "publisher"`, `"comment": "tested"`, `"created": "`,
	)

	developer.succeeds("", "artifact", "rm", "src/1/app.jar", "prod/1/app.jar")
	admin.fails("the file is not stored", "", "release", "create", "trashed", "1", "--build", "app/1")
	admin.fails("not_found", "", "build", "promote", "app", "1", "prod")
	admin.succeeds("", "trash", "restore", "src/1/app.jar")
}

func TestFailedUploadLeavesNoBuildRun(t *testing.T) {
	t.Parallel()

	_, developer, publisher, jar := deliveryUsers(t)

	developer.succeeds("", "artifact", "upload", jar, "src/7/app.jar", "--build", "app/7")
	developer.succeeds("", "build", "publish", "app", "7")

	publisher.fails("no delete permission", "", "artifact", "upload", jar, "src/7/app.jar", "--build", "app/7")
	publisher.fails("no run app/7 is recorded locally", "", "build", "publish", "app", "7")

	builds := filepath.Join(filepath.Dir(publisher.config), "builds", "app")

	err := filepath.WalkDir(builds, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(entry.Name(), ".json") {
			t.Errorf("the failed upload left %s", path)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	publisher.succeeds("", "artifact", "upload", jar, "src/8/app.jar", "--build", "app/8")
	publisher.fails("no delete permission", "", "artifact", "upload", jar, "src/7/app.jar", "--build", "app/8")
	publisher.holds(publisher.succeeds("", "build", "publish", "app", "8"), "1 modules, 1 artifacts")
}

func TestReleaseExportNeedsOnlyTheReleasePermission(t *testing.T) {
	t.Parallel()

	admin, developer, publisher, jar := deliveryUsers(t)

	admin.succeeds("", "permission", "create", "releases", "--resource", "release", "--include", "app/**",
		"--users", "developer", "--actions", "read,write")
	admin.succeeds("", "permission", "create", "release-readers", "--resource", "release", "--include", "app/**",
		"--users", "publisher", "--actions", "read")
	developer.succeeds("", "artifact", "upload", jar, "src/1/app.jar")
	developer.succeeds("", "release", "create", "app", "1.0", "--file", "src/1/app.jar")

	archivePath := "releases/app/versions/1.0/archive"
	developer.isRefused("not exported yet", archivePath)

	archive := filepath.Join(filepath.Dir(jar), "app.zip")
	developer.holds(
		developer.succeeds("", "release", "export", "app", "1.0", "--file", archive),
		"exported to "+archive,
	)

	if st, err := os.Stat(archive); err != nil || st.Size() == 0 {
		t.Errorf("the exported archive: %v", err)
	}

	developer.lacks(developer.succeeds("", "repository", "list"), "release-bundles")
	publisher.fails("does not grant write", "", "release", "export", "app", "1.0", "--file", archive)
	publisher.isRefused("does not grant write", archivePath)

	admin.succeeds("Delivery-pass-1\n", "user", "create", "outsider", "--password-stdin")
	admin.signIn("outsider", "Delivery-pass-1").isRefused("release not found", archivePath)
}
