//go:build integration

package integration

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// checksumMember is a member of a virtual repository and what it has.
type checksumMember struct {
	name  string
	local bool
	// file is whether it has the file, and sum whether it has a checksum file.
	file, sum bool
	// sumFails is whether its upstream fails for the checksum file only.
	sumFails bool
	// stored is whether a remote has cached the file before it goes down.
	stored, down bool
}

var checksumMembers = []checksumMember{
	{
		name:  "local",
		local: true,
		file:  true,
	},
	{
		name:  "local-empty",
		local: true,
	},
	{
		name: "remote",
		file: true,
		sum:  true,
	},
	{
		name: "remote-without-checksums",
		file: true,
	},
	{
		name:     "remote-failing-checksums",
		file:     true,
		sumFails: true,
	},
	{
		name: "remote-empty",
	},
	{
		name: "remote-down",
		down: true,
	},
	{
		name:   "remote-stored",
		file:   true,
		sum:    true,
		stored: true,
	},
	{
		name:   "remote-stored-down",
		file:   true,
		sum:    true,
		stored: true,
		down:   true,
	},
}

func createChecksumRepository(t *testing.T, srv *httptest.Server, name, config string) {
	t.Helper()

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/repositories/" + name,
		body:   config,
	}); resp.StatusCode >= 300 {
		t.Fatalf("create %s = %d %s", name, resp.StatusCode, body)
	}
}

func TestChecksumBelongsToTheServedFile(t *testing.T) {
	t.Parallel()

	var (
		down      atomic.Bool
		downloads sync.Map
	)

	members := map[string]checksumMember{}
	for _, m := range checksumMembers {
		members[m.name] = m
	}

	// An upstream's path is /<repository>/<member>/<path of the file>.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		name, _, _ := strings.Cut(rest, "/")
		m := members[name]
		_, sum := strings.CutSuffix(r.URL.Path, ".sha1")

		switch {
		case m.down && (!m.stored || down.Load()), sum && m.sumFails:
			w.WriteHeader(http.StatusInternalServerError)
		case !sum && m.file:
			downloads.Store(repo, true)

			_, _ = io.WriteString(w, repo) //nolint:gosec // the test reads it, not a browser
		case sum && m.sum:
			_, _ = io.WriteString(w, sha1Hex(repo)) //nolint:gosec // the test reads it, not a browser
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	type pair struct {
		virtual, path string
		repos         [2]string
		members       [2]checksumMember
	}

	paths := []string{
		"/org/acme/lib/1.0/lib-1.0.jar",
		"/org/acme/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar",
	}
	pairs := make([]pair, 0, len(paths)*len(checksumMembers)*len(checksumMembers))

	for _, path := range paths {
		for _, first := range checksumMembers {
			for _, second := range checksumMembers {
				p := pair{
					virtual: fmt.Sprintf("virtual-%d", len(pairs)),
					path:    path,
					members: [2]checksumMember{
						first,
						second,
					},
				}

				for i, m := range p.members {
					repo := fmt.Sprintf("member-%d-%d", len(pairs), i)
					p.repos[i] = repo

					if m.local {
						createChecksumRepository(t, srv, repo, `{"rclass":"local","packageType":"maven"}`)
					} else {
						createChecksumRepository(t, srv, repo, fmt.Sprintf(
							`{"rclass":"remote","packageType":"maven","url":%q}`, upstream.URL+"/"+repo+"/"+m.name,
						))
					}

					if m.local && m.file {
						if resp, body := do(t, srv, call{
							method: "PUT",
							path:   "/artifactory/" + repo + path,
							body:   repo,
						}); resp.StatusCode >= 300 {
							t.Fatalf("upload to %s = %d %s", repo, resp.StatusCode, body)
						}
					}

					if m.stored {
						if status, body := adminContent(t, srv, repo+path); status != http.StatusOK {
							t.Fatalf("store %s = %d %s", repo, status, body)
						}
					}
				}

				createChecksumRepository(t, srv, p.virtual, fmt.Sprintf(
					`{"rclass":"virtual","packageType":"maven","repositories":[%q,%q]}`, p.repos[0], p.repos[1],
				))

				pairs = append(pairs, p)
			}
		}
	}

	down.Store(true)
	downloads.Clear()

	for _, p := range pairs {
		name := fmt.Sprintf("[%s, %s] %s", p.members[0].name, p.members[1].name, p.path)
		sumStatus, sum := adminContent(t, srv, p.virtual+p.path+".sha1")

		for i, m := range p.members {
			if _, downloaded := downloads.Load(p.repos[i]); downloaded && m.sum {
				t.Errorf("%s: the checksum request downloaded the file of member %d", name, i)
			}
		}

		status, file := adminContent(t, srv, p.virtual+p.path)
		if sumStatus != status {
			t.Errorf("%s: the file answers %d and its checksum %d %s", name, status, sumStatus, sum)
		} else if status == http.StatusOK && sum != sha1Hex(file) {
			t.Errorf("%s: serves %q with the checksum %q", name, file, sum)
		}
	}
}

func TestUploadedChecksumFileIsServedWithoutItsBase(t *testing.T) {
	t.Parallel()

	const (
		path    = "/r/checksums.sha256"
		content = "abc  tool.tar.gz"
	)

	for name, status := range map[string]int{
		"down":     http.StatusServiceUnavailable,
		"has-own":  http.StatusOK,
		"has-none": http.StatusNotFound,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var asked atomic.Int32

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				w.WriteHeader(status)

				_, _ = io.WriteString(w, "another file")
			}))
			t.Cleanup(upstream.Close)

			srv := server(t)

			createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"generic"}`)
			createChecksumRepository(t, srv, "upstream", fmt.Sprintf(
				`{"rclass":"remote","packageType":"generic","url":%q}`, upstream.URL,
			))
			createChecksumRepository(
				t,
				srv,
				"files",
				`{"rclass":"virtual","packageType":"generic","repositories":["own","upstream"]}`,
			)

			if resp, body := do(t, srv, call{
				method: "PUT",
				path:   "/artifactory/own" + path,
				body:   content,
			}); resp.StatusCode >= 300 {
				t.Fatalf("upload = %d %s", resp.StatusCode, body)
			}

			if status, body := adminContent(t, srv, "files"+path); status != http.StatusOK || body != content {
				t.Errorf("GET = %d %q, want the uploaded file", status, body)
			}

			if n := asked.Load(); n != 0 {
				t.Errorf("the upstream got %d requests for a file of a local member", n)
			}
		})
	}
}

func TestChecksumNeedsAccessToItsFile(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			_, _ = io.WriteString(w, sha1Hex("content"))
			return
		}

		_, _ = io.WriteString(w, "content")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"generic"}`)
	createChecksumRepository(t, srv, "upstream", fmt.Sprintf(
		`{"rclass":"remote","packageType":"generic","url":%q}`, upstream.URL,
	))
	createChecksumRepository(
		t,
		srv,
		"files",
		`{"rclass":"virtual","packageType":"generic","repositories":["own","upstream"]}`,
	)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/own/open/own.txt",
			body:   "content",
		},
		{
			method: "PUT",
			path:   "/artifactory/own/secret/own.txt",
			body:   "content",
		},
		{
			method: "PUT",
			path:   "/artifactory/own/open/alone.txt.sha1",
			body:   "an uploaded checksum file",
		},
		{
			method: "PUT",
			path:   "/artifactory/own/open/own.txt.sha512",
			body:   "an uploaded checksum file",
		},
		{
			method: "PUT",
			path:   "/artifactory/own/secret/own.txt.sha512",
			body:   "an uploaded checksum file",
		},
		{
			method: "PUT",
			path:   "/artifactory/own/secret/alone.txt.sha1",
			body:   "an uploaded checksum file",
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/reader",
			body:   `{"email":"reader@example.com","password":"Reader-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/members",
			body: `{"name":"members","repo":{"repositories":["own","upstream"],"include-patterns":["**"],` +
				`"exclude-patterns":["secret/*.txt"],"actions":{"users":{"reader":["read"]}}}}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/virtual",
			body: `{"name":"virtual","repo":{"repositories":["files"],"include-patterns":["**"],` +
				`"actions":{"users":{"reader":["read"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	// Every file is cached, so that -cache paths find it.
	for _, path := range []string{
		"upstream/open/published.txt.sha1",
		"upstream/secret/published.txt.sha1",
	} {
		if status, body := adminContent(t, srv, path); status != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, status, body)
		}
	}

	for path, allowed := range map[string]bool{
		"own/open/alone.txt.sha1":                  true,
		"files/open/alone.txt.sha1":                true,
		"own/open/own.txt.sha512":                  true,
		"own/secret/own.txt.sha512":                false,
		"files/secret/own.txt.sha512":              false,
		"own/open/own.txt":                         true,
		"own/open/own.txt.sha1":                    true,
		"own/secret/own.txt":                       false,
		"own/secret/own.txt.sha1":                  false,
		"own/secret/absent.txt.sha1":               false,
		"own/secret/alone.txt.sha1":                false,
		"upstream/open/published.txt":              true,
		"upstream/open/published.txt.sha1":         true,
		"upstream/secret/published.txt":            false,
		"upstream/secret/published.txt.sha1":       false,
		"files/open/own.txt.sha1":                  true,
		"files/secret/own.txt":                     false,
		"files/secret/own.txt.sha1":                false,
		"files/secret/published.txt":               false,
		"files/secret/published.txt.sha1":          false,
		"files/secret/alone.txt.sha1":              false,
		"own/secret/own.txt/.sha1":                 false,
		"own/secret/own.txt//.sha256":              false,
		"own/secret/own.txt%2F.sha1":               false,
		"files/secret/own.txt/.sha1":               false,
		"upstream/secret/published.txt/.sha1":      false,
		"own/secret/own.txt.sha1/":                 false,
		"upstream/open/published.txt.sha1/":        true,
		"upstream/secret/published.txt.sha1/":      false,
		"files/secret/published.txt.sha1/":         false,
		"upstream-cache/open/published.txt.sha1":   true,
		"upstream-cache/secret/published.txt.sha1": false,
	} {
		resp, body := do(t, srv, call{
			method:  "GET",
			path:    "/artifactory/" + path,
			headers: basicAuthHeader("reader", "Reader-pass-1"),
		})
		if (resp.StatusCode == http.StatusOK) != allowed || resp.StatusCode >= 500 {
			t.Errorf("GET %s = %d %s, want it allowed: %t", path, resp.StatusCode, body, allowed)
		}

		if allowed {
			continue
		}

		if resp, body := do(t, srv, call{
			method:  "GET",
			path:    "/api/v1/files/" + path,
			headers: basicAuthHeader("reader", "Reader-pass-1"),
		}); resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s from the Relic API = %d %s, want it refused", path, resp.StatusCode, body)
		}
	}
}

func TestMergedMetadataChecksumNeedsAccessToTheMetadata(t *testing.T) {
	t.Parallel()

	const metadata = "/org/acme/lib/maven-metadata.xml"

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"maven"}`)
	createChecksumRepository(t, srv, "maven", `{"rclass":"virtual","packageType":"maven","repositories":["own"]}`)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/own/org/acme/lib/1.0/lib-1.0.pom",
			body: "<project><modelVersion>4.0.0</modelVersion><groupId>org.acme</groupId>" +
				"<artifactId>lib</artifactId><version>1.0</version></project>",
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/reader",
			body:   `{"email":"reader@example.com","password":"Reader-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/reader",
			body: `{"name":"reader","repo":{"repositories":["own","maven"],"include-patterns":["**"],` +
				`"exclude-patterns":["**/maven-metadata.xml"],"actions":{"users":{"reader":["read"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	if status, body := adminContent(t, srv, "maven"+metadata+".sha1"); status != http.StatusOK {
		t.Fatalf("an administrator gets %d %s", status, body)
	}

	for _, path := range []string{
		metadata,
		metadata + ".sha1",
		metadata + ".sha1/",
		metadata + "/.sha1",
	} {
		if resp, body := do(t, srv, call{
			method:  "GET",
			path:    "/artifactory/maven" + path,
			headers: basicAuthHeader("reader", "Reader-pass-1"),
		}); resp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s = %d %s, want 403", path, resp.StatusCode, body)
		}
	}
}

func TestFolderNamedLikeAChecksumFileIsListed(t *testing.T) {
	t.Parallel()

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"generic"}`)
	createChecksumRepository(t, srv, "files", `{"rclass":"virtual","packageType":"generic","repositories":["own"]}`)

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/own/dist/tool.sha256/a.txt",
		body:   "content",
	}); resp.StatusCode >= 300 {
		t.Fatalf("upload = %d %s", resp.StatusCode, body)
	}

	for _, path := range []string{
		"own/dist/tool.sha256",
		"own/dist/tool.sha256/",
		"files/dist/tool.sha256",
	} {
		if status, body := adminContent(t, srv, path); status != http.StatusOK || !strings.Contains(body, "a.txt") {
			t.Errorf("GET %s = %d %s, want the folder's listing", path, status, body)
		}
	}
}

func TestChecksumOfAMemberWhoseUpstreamIsBusyForItOnly(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		_, _ = io.WriteString(w, "from the upstream")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"generic"}`)
	createChecksumRepository(t, srv, "upstream", fmt.Sprintf(
		`{"rclass":"remote","packageType":"generic","url":%q}`, upstream.URL,
	))
	createChecksumRepository(
		t,
		srv,
		"files",
		`{"rclass":"virtual","packageType":"generic","repositories":["upstream","own"]}`,
	)

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/own/a.bin",
		body:   "a local file",
	}); resp.StatusCode >= 300 {
		t.Fatalf("upload = %d %s", resp.StatusCode, body)
	}

	status, sum := adminContent(t, srv, "files/a.bin.sha1")
	if status != http.StatusOK || sum != sha1Hex("from the upstream") {
		t.Errorf("the checksum = %d %s, want that of the upstream's file", status, sum)
	}

	if _, file := adminContent(t, srv, "files/a.bin"); file != "from the upstream" {
		t.Errorf("the file = %q, want the upstream's", file)
	}
}

func TestLocalOnlyChecksumFileNeverReachesRemotes(t *testing.T) {
	t.Parallel()

	var asked atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			asked.Add(1)
		}

		_, _ = io.WriteString(w, "from the upstream")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"generic"}`)
	createChecksumRepository(t, srv, "upstream", fmt.Sprintf(
		`{"rclass":"remote","packageType":"generic","url":%q}`, upstream.URL,
	))

	if resp, body := do(t, srv, call{
		method: "POST",
		path:   "/api/v1/repositories",
		body: `{"name":"files","class":"REPOSITORY_CLASS_VIRTUAL","virtual":` +
			`{"members":["upstream","own"],"localOnlyPatterns":["acme/*.sha1"]}}`,
		headers: map[string]string{
			"Content-Type": "application/json",
		},
	}); resp.StatusCode >= 300 {
		t.Fatalf("create files = %d %s", resp.StatusCode, body)
	}

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/own/acme/a.bin",
		body:   "a local file",
	}); resp.StatusCode >= 300 {
		t.Fatalf("upload = %d %s", resp.StatusCode, body)
	}

	status, sum := adminContent(t, srv, "files/acme/a.bin.sha1")
	if status != http.StatusOK || sum != sha1Hex("from the upstream") {
		t.Errorf("the checksum = %d %s, want that of the upstream's file, which is served", status, sum)
	}

	if n := asked.Load(); n != 0 {
		t.Errorf("the upstream got %d requests for a local-only checksum file", n)
	}

	if status, body := adminContent(t, srv, "files/open/a.bin.sha1"); status != http.StatusOK {
		t.Errorf("another checksum file = %d %s, want 200", status, body)
	}

	if n := asked.Load(); n != 1 {
		t.Errorf("the upstream got %d requests for the other checksum file, want 1", n)
	}
}
