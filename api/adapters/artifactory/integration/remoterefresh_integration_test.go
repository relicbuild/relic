//go:build integration

package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
		_, body := adminContent(t, srv, strings.TrimPrefix(f.path, "/artifactory/"))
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
