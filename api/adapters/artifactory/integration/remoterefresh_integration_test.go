//go:build integration

package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/platform/database/databasetest"
)

func TestRemoteRepositoriesRefreshWhatTheirUpstreamReplaces(t *testing.T) {
	t.Parallel()

	var generation atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := fmt.Sprintf("%s %d", strings.TrimSuffix(r.URL.Path, ".sha1"), generation.Load())
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			body = sha1Hex(body)
		}

		_, _ = io.WriteString(w, body) //nolint:gosec // the test reads it, not a browser
	}))
	t.Cleanup(upstream.Close)

	srv, db := serverDB(t)

	for _, format := range []string{
		"maven",
		"debian",
		"nix",
	} {
		do(t, srv, call{
			method: "PUT",
			path:   "/artifactory/api/repositories/" + format + "-remote",
			body:   fmt.Sprintf(`{"rclass":"remote","packageType":%q,"url":%q}`, format, upstream.URL),
		})
	}

	const (
		hash = "0rn6fi03mg88dfq7f7rfxrk8pyi7gvzyphpc75nq78cyrk8c3ac1"
		path = "0rn6fi03mg88dfq7f7rfxrk8pyi7gvzy"
	)

	files := []struct {
		path      string
		refreshed bool
	}{
		{
			path:      "/artifactory/maven-remote/org/acme/lib/maven-metadata.xml",
			refreshed: true,
		},
		{
			path:      "/artifactory/maven-remote/org/acme/lib/maven-metadata.xml.sha1",
			refreshed: true,
		},
		{
			path:      "/artifactory/maven-remote/org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar",
			refreshed: true,
		},
		{
			path:      "/artifactory/maven-remote/org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar.sha1",
			refreshed: true,
		},
		{
			path: "/artifactory/maven-remote/org/acme/lib/1.1-SNAPSHOT/lib-1.1-20261220.101010-1.jar",
		},
		{
			path: "/artifactory/maven-remote/org/acme/lib/1.0/lib-1.0.jar",
		},
		{
			path:      "/artifactory/debian-remote/dists/stable/InRelease",
			refreshed: true,
		},
		{
			path:      "/artifactory/debian-remote/dists/stable/main/source/Sources.gz",
			refreshed: true,
		},
		{
			path:      "/artifactory/debian-remote/dists/stable/main/i18n/Translation-en.bz2",
			refreshed: true,
		},
		{
			path:      "/artifactory/debian-remote/dists/stable/main/Contents-amd64.gz",
			refreshed: true,
		},
		{
			path: "/artifactory/debian-remote/dists/stable/main/i18n/by-hash/SHA256/" + strings.Repeat("a", 64),
		},
		{
			path: "/artifactory/debian-remote/pool/main/a/acme_1.0_amd64.deb",
		},
		{
			path:      "/artifactory/api/nix/nix-remote/" + path + ".narinfo",
			refreshed: true,
		},
		{
			path: "/artifactory/api/nix/nix-remote/nar/" + hash + ".nar.xz",
		},
	}

	first := map[string]string{}

	for _, f := range files {
		status, body := adminContent(t, srv, strings.TrimPrefix(f.path, "/artifactory/"))
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d %s", f.path, status, body)
		}

		first[f.path] = body
	}

	generation.Add(1)
	databasetest.AgeItems(t, db, 3*time.Hour)

	for _, f := range files {
		status, body := adminContent(t, srv, strings.TrimPrefix(f.path, "/artifactory/"))
		if status != http.StatusOK {
			t.Fatalf("GET %s after the cache period = %d %s", f.path, status, body)
		}

		if (body != first[f.path]) != f.refreshed {
			t.Errorf(
				"GET %s after the cache period = %q, first %q; want it refreshed: %t",
				f.path,
				body,
				first[f.path],
				f.refreshed,
			)
		}
	}

	metadata := "maven-remote/org/acme/lib/maven-metadata.xml"
	_, body := adminContent(t, srv, metadata)

	if _, sum := adminContent(
		t,
		srv,
		metadata+".sha1",
	); sum != sha1Hex(body) {
		t.Errorf("maven-metadata.xml.sha1 = %q, not the checksum of the served file", sum)
	}
}

func TestChecksumsMatchTheServedSnapshot(t *testing.T) {
	t.Parallel()

	const (
		folder   = "/org/acme/lib/1.1-SNAPSHOT/"
		snapshot = folder + "lib-1.1-SNAPSHOT.jar"
		unseen   = folder + "unseen-1.1-SNAPSHOT.jar"
	)

	var (
		generation atomic.Int32
		unseenJars atomic.Int32
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == unseen {
			unseenJars.Add(1)
		}

		content := fmt.Sprintf("jar %d", generation.Load())
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			content = sha1Hex(content)
		}

		_, _ = io.WriteString(w, content)
	}))
	t.Cleanup(upstream.Close)

	srv, db := serverDB(t)

	do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/repositories/maven-remote",
		body:   fmt.Sprintf(`{"rclass":"remote","packageType":"maven","url":%q}`, upstream.URL),
	})
	do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/repositories/maven",
		body:   `{"rclass":"virtual","packageType":"maven","repositories":["maven-remote"]}`,
	})

	for _, repo := range []string{
		"maven",
		"maven-remote",
	} {
		if _, sum := adminContent(t, srv, repo+unseen+".sha1"); sum != sha1Hex("jar 0") {
			t.Errorf("%s: checksum of a snapshot that is not cached = %q", repo, sum)
		}
	}

	if n := unseenJars.Load(); n != 0 {
		t.Errorf("asking for a checksum downloaded the snapshot %d times", n)
	}

	for step := range 4 {
		for _, repo := range []string{
			"maven",
			"maven-remote",
		} {
			_, jar := adminContent(t, srv, repo+snapshot)
			if _, sum := adminContent(t, srv, repo+snapshot+".sha1"); sum != sha1Hex(jar) {
				t.Errorf("step %d, %s: .sha1 = %q, want the checksum of %q", step, repo, sum, jar)
			}
		}

		generation.Add(1)

		if step%2 == 1 {
			databasetest.AgeItems(t, db, 3*time.Hour)
		}
	}
}

func TestChecksumsNeedReadAccessToTheMember(t *testing.T) {
	t.Parallel()

	const path = "/org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "jar")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/maven-remote",
			body:   fmt.Sprintf(`{"rclass":"remote","packageType":"maven","url":%q}`, upstream.URL),
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/maven",
			body:   `{"rclass":"virtual","packageType":"maven","repositories":["maven-remote"]}`,
		},
		{
			method: "GET",
			path:   "/artifactory/maven" + path,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/reader",
			body:   `{"email":"reader@example.com","password":"Reader-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/reader",
			body: `{"name":"reader","repo":{"repositories":["maven"],"include-patterns":["**"],` +
				`"actions":{"users":{"reader":["read"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	read := func(want int) {
		t.Helper()

		for _, suffix := range []string{
			"",
			".sha1",
		} {
			resp, body := do(t, srv, call{
				method:  "GET",
				path:    "/artifactory/maven" + path + suffix,
				headers: basicAuthHeader("reader", "Reader-pass-1"),
			})
			if resp.StatusCode != want {
				t.Errorf("GET %s = %d %s, want %d", path+suffix, resp.StatusCode, body, want)
			}
		}
	}

	read(http.StatusNotFound)

	if resp, body := do(t, srv, call{
		method: "POST",
		path:   "/artifactory/api/v2/security/permissions/member",
		body: `{"name":"member","repo":{"repositories":["maven-remote"],"include-patterns":["**"],` +
			`"actions":{"users":{"reader":["read"]}}}}`,
	}); resp.StatusCode >= 300 {
		t.Fatalf("grant the member = %d %s", resp.StatusCode, body)
	}

	read(http.StatusOK)
}

func TestChecksumsFollowTheOrderOfVirtualMembers(t *testing.T) {
	t.Parallel()

	const (
		folder = "/org/acme/lib/1.1-SNAPSHOT/"
		both   = folder + "both-1.1-SNAPSHOT.jar"
		second = folder + "second-1.1-SNAPSHOT.jar"
		// silent has no checksum at the first upstream.
		silent = folder + "silent-1.1-SNAPSHOT.jar"
	)

	var jars atomic.Int32

	serve := func(content string, paths ...string) string {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path, sum := strings.CutSuffix(r.URL.Path, ".sha1")

			switch {
			case !slices.Contains(paths, path), sum && path == silent && content == "first":
				w.WriteHeader(http.StatusNotFound)
			case sum:
				_, _ = io.WriteString(w, sha1Hex(content))
			default:
				jars.Add(1)

				_, _ = io.WriteString(w, content)
			}
		}))
		t.Cleanup(upstream.Close)

		return upstream.URL
	}

	srv := server(t)

	for _, c := range []call{
		{
			path: "first-remote",
			body: fmt.Sprintf(`{"rclass":"remote","packageType":"maven","url":%q}`, serve("first", both, silent)),
		},
		{
			path: "second-remote",
			body: fmt.Sprintf(`{"rclass":"remote","packageType":"maven","url":%q}`, serve("second", both, second, silent)),
		},
		{
			path: "maven",
			body: `{"rclass":"virtual","packageType":"maven","repositories":["first-remote","second-remote"]}`,
		},
	} {
		c.method, c.path = "PUT", "/artifactory/api/repositories/"+c.path
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("PUT %s = %d %s", c.path, resp.StatusCode, body)
		}
	}

	for _, path := range []string{
		both,
		second,
		silent,
	} {
		if status, body := adminContent(t, srv, "second-remote"+path); status != http.StatusOK {
			t.Fatalf("GET second-remote%s = %d %s", path, status, body)
		}
	}

	stored := jars.Load()

	for path, want := range map[string]string{
		both:   "first",
		second: "second",
	} {
		if _, sum := adminContent(t, srv, "maven"+path+".sha1"); sum != sha1Hex(want) {
			t.Errorf("checksum of %s = %q, want the one of %q", path, sum, want)
		}
	}

	if n := jars.Load(); n != stored {
		t.Errorf("asking for checksums downloaded %d files", n-stored)
	}

	if _, sum := adminContent(t, srv, "maven"+silent+".sha1"); sum != sha1Hex("first") {
		t.Errorf("checksum of a file whose first upstream publishes none = %q, want the one of that file", sum)
	}

	for path, want := range map[string]string{
		both:   "first",
		second: "second",
		silent: "first",
	} {
		if _, jar := adminContent(t, srv, "maven"+path); jar != want {
			t.Errorf("the virtual repository serves %q at %s, want %q", jar, path, want)
		}
	}
}

func TestChecksumOfALocalMemberWins(t *testing.T) {
	t.Parallel()

	const path = "/org/acme/lib/1.0/lib-1.0.jar"

	var lookups atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)

		if strings.HasSuffix(r.URL.Path, ".sha1") {
			_, _ = io.WriteString(w, sha1Hex("original"))
			return
		}

		_, _ = io.WriteString(w, "original")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	for _, c := range []call{
		{
			path: "/artifactory/api/repositories/patched",
			body: `{"rclass":"local","packageType":"maven"}`,
		},
		{
			path: "/artifactory/api/repositories/central",
			body: fmt.Sprintf(`{"rclass":"remote","packageType":"maven","url":%q}`, upstream.URL),
		},
		{
			path: "/artifactory/api/repositories/maven",
			body: `{"rclass":"virtual","packageType":"maven","repositories":["patched","central"]}`,
		},
		{
			path: "/artifactory/patched" + path,
			body: "patched",
		},
	} {
		c.method = "PUT"
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("PUT %s = %d %s", c.path, resp.StatusCode, body)
		}
	}

	for repo, want := range map[string]string{
		"maven":   "patched",
		"central": "original",
	} {
		_, jar := adminContent(t, srv, repo+path)
		if _, sum := adminContent(t, srv, repo+path+".sha1"); jar != want || sum != sha1Hex(want) {
			t.Errorf("%s serves %q with checksum %q, want %q and its checksum", repo, jar, sum, want)
		}
	}

	asked := lookups.Load()

	if status, sum := adminContent(
		t,
		srv,
		"maven"+strings.Replace(path, "1.0.jar", "1.0.pom", 1)+".sha1",
	); status != 200 ||
		lookups.Load()-asked != 1 {
		t.Errorf("a checksum that is not stored = %d %q after %d requests, want one", status, sum, lookups.Load()-asked)
	}
}

func TestChecksumOfAFileTheUserMayNotReadIsRefused(t *testing.T) {
	t.Parallel()

	reader := restrictedUser{
		name:     "reader",
		password: "Reader-pass-1",
		actions:  `["read"]`,
	}
	srv := guardedRepository(t)

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/security/users/" + reader.name,
		body:   `{"email":"reader@example.com","password":"` + reader.password + `"}`,
	}); resp.StatusCode >= 300 {
		t.Fatalf("create the user = %d %s", resp.StatusCode, body)
	}

	if resp, body := do(t, srv, call{
		method: "POST",
		path:   "/artifactory/api/v2/security/permissions/reader",
		body: `{"name":"reader","repo":{"repositories":["guarded-local"],"include-patterns":["**"],` +
			`"exclude-patterns":["**/s.txt"],"actions":{"users":{"reader":` + reader.actions + `}}}}`,
	}); resp.StatusCode >= 300 {
		t.Fatalf("grant the repository = %d %s", resp.StatusCode, body)
	}

	for path, want := range map[string]int{
		"src/public.txt":          http.StatusOK,
		"src/public.txt.sha1":     http.StatusOK,
		"src/secret/s.txt":        http.StatusForbidden,
		"src/secret/s.txt.sha1":   http.StatusForbidden,
		"src/secret/s.txt.sha256": http.StatusForbidden,
	} {
		resp, body := do(t, srv, call{
			method:  "GET",
			path:    "/artifactory/guarded-local/" + path,
			headers: basicAuthHeader(reader.name, reader.password),
		})
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d %s, want %d", path, resp.StatusCode, body, want)
		}
	}
}
