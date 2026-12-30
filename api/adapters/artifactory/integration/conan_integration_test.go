//go:build integration

package integration

import (
	"crypto/sha1" //nolint:gosec // Conan sends SHA-1 checksums
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func sha1Hex(s string) string {
	sum := sha1.Sum([]byte(s)) //nolint:gosec // Conan's checksum
	return hex.EncodeToString(sum[:])
}

func TestConanRepository(t *testing.T) {
	t.Parallel()
	srv := server(t)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/conan-local",
			body:   `{"rclass":"local","packageType":"conan"}`,
		},
	)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/conan",
			body:   `{"rclass":"virtual","packageType":"conan","repositories":["conan-local"],"defaultDeploymentRepo":"conan-local"}`,
		},
	)

	const (
		R   = "/artifactory/api/conan/conan"
		ref = R + "/v2/conans/hello/1.0/_/_"
	)

	resp, _ := do(t, srv, call{
		method: "GET",
		path:   R + "/v1/ping",
		noAuth: true,
	})
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("X-Conan-Server-Capabilities"), "revisions") {
		t.Fatalf("ping = %d %v", resp.StatusCode, resp.Header)
	}

	if resp, _ := do(t, srv, call{
		method: "GET",
		path:   ref + "/latest",
		noAuth: true,
	}); resp.StatusCode != 401 {
		t.Errorf("anonymous latest = %d, want 401", resp.StatusCode)
	}

	resp, token := do(t, srv, call{
		method: "GET",
		path:   R + "/v2/users/authenticate",
	})
	if resp.StatusCode != 200 || token == "" {
		t.Fatalf("authenticate = %d", resp.StatusCode)
	}

	bearer := map[string]string{
		"Authorization": "Bearer " + token,
	}
	if _, who := do(
		t,
		srv,
		call{
			method:  "GET",
			path:    R + "/v2/users/check_credentials",
			headers: bearer,
			noAuth:  true,
		},
	); who != "admin" {
		t.Errorf("check_credentials = %q", who)
	}

	if resp, _ := do(t, srv, call{
		method: "GET",
		path:   ref + "/latest",
	}); resp.StatusCode != 404 {
		t.Errorf("latest before upload = %d, want 404", resp.StatusCode)
	}

	recipe := map[string]string{
		"conan_export.tgz":  "export",
		"conanfile.py":      "from conan import ConanFile",
		"conanmanifest.txt": "manifest r1",
	}
	put := func(url, body string) int {
		resp, _ := do(
			t,
			srv,
			call{
				method: "PUT",
				path:   url,
				body:   body,
				headers: map[string]string{
					"X-Checksum-Sha1": sha1Hex(body),
				},
			},
		)

		return resp.StatusCode
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "PUT",
			path:   ref + "/revisions/r1/files/conan_export.tgz",
			headers: map[string]string{
				"X-Checksum-Deploy": "true",
				"X-Checksum-Sha1":   sha1Hex("export"),
			},
		},
	); resp.StatusCode != 404 {
		t.Errorf("checksum deploy of unknown content = %d, want 404", resp.StatusCode)
	}

	for _, f := range []string{
		"conan_export.tgz",
		"conanfile.py",
	} {
		if code := put(ref+"/revisions/r1/files/"+f, recipe[f]); code != 201 {
			t.Fatalf("upload %s = %d", f, code)
		}
	}

	if resp, _ := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions",
	}); resp.StatusCode != 404 {
		t.Errorf("revisions before manifest = %d, want 404", resp.StatusCode)
	}

	if code := put(ref+"/revisions/r1/files/conanmanifest.txt", recipe["conanmanifest.txt"]); code != 201 {
		t.Fatalf("upload manifest = %d", code)
	}

	resp, latest := do(t, srv, call{
		method: "GET",
		path:   ref + "/latest",
	})
	if resp.StatusCode != 200 || !strings.Contains(latest, `"revision":"r1"`) ||
		resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("latest = %d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), latest)
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "PUT",
			path:   ref + "/revisions/r2/files/conan_export.tgz",
			headers: map[string]string{
				"X-Checksum-Deploy": "true",
				"X-Checksum-Sha1":   sha1Hex("export"),
			},
		},
	); resp.StatusCode != 201 {
		t.Errorf("checksum deploy of known content = %d, want 201", resp.StatusCode)
	}

	put(ref+"/revisions/r2/files/conanfile.py", "v2")
	put(ref+"/revisions/r2/files/conanmanifest.txt", "manifest r2")

	if _, latest := do(t, srv, call{
		method: "GET",
		path:   ref + "/latest",
	}); !strings.Contains(
		latest,
		`"revision":"r2"`,
	) {
		t.Errorf("latest after r2 = %s", latest)
	}

	resp, revs := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions",
	})

	var listed struct {
		Revisions []struct {
			Revision string `json:"revision"`
		} `json:"revisions"`
	}
	if err := json.Unmarshal([]byte(revs), &listed); resp.StatusCode != 200 || err != nil ||
		len(listed.Revisions) != 2 || listed.Revisions[0].Revision != "r2" || listed.Revisions[1].Revision != "r1" {
		t.Errorf("revisions = %d %s, want r2 then r1", resp.StatusCode, revs)
	}

	if _, files := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions/r1/files",
	}); !strings.Contains(
		files,
		`"conanfile.py":{}`,
	) {
		t.Errorf("files = %s", files)
	}

	if resp, got := do(
		t,
		srv,
		call{
			method: "GET",
			path:   ref + "/revisions/r1/files/conanfile.py",
		},
	); resp.StatusCode != 200 ||
		got != recipe["conanfile.py"] {
		t.Errorf("download = %d %q", resp.StatusCode, got)
	}

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/publisher",
			body:   `{"email":"publisher@example.com","password":"Publisher-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/conan-write",
			body: `{"name":"conan-write","repo":{"repositories":["conan-local","conan"],` +
				`"actions":{"users":{"publisher":["read","write"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	for _, upload := range []struct {
		name, file, content string
		byChecksum          bool
		want                int
	}{
		{
			name:    "other content",
			file:    "conanfile.py",
			content: "from elsewhere",
			want:    403,
		},
		{
			name:       "other content by checksum",
			file:       "conanfile.py",
			content:    "export",
			byChecksum: true,
			want:       403,
		},
		{
			name:    "the same content",
			file:    "conanfile.py",
			content: recipe["conanfile.py"],
			want:    201,
		},
		{
			name:    "a new file",
			file:    "conan_sources.tgz",
			content: "sources",
			want:    201,
		},
	} {
		headers := basicAuthHeader("publisher", "Publisher-pass-1")
		headers["X-Checksum-Sha1"] = sha1Hex(upload.content)

		if upload.byChecksum {
			headers["X-Checksum-Deploy"] = "true"
		}

		if resp, body := do(t, srv, call{
			method:  "PUT",
			path:    ref + "/revisions/r1/files/" + upload.file,
			body:    upload.content,
			noAuth:  true,
			headers: headers,
		}); resp.StatusCode != upload.want {
			t.Errorf("upload of %s without delete = %d %s, want %d", upload.name, resp.StatusCode, body, upload.want)
		}
	}

	if _, got := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions/r1/files/conanfile.py",
	}); got != recipe["conanfile.py"] {
		t.Errorf("conanfile.py after the refused uploads = %q", got)
	}

	pkg := ref + "/revisions/r1/packages/pid1/revisions/p1/files/"
	put(pkg+"conan_package.tgz", "binary")
	put(pkg+"conaninfo.txt", "[settings]\nos=Linux\n")
	put(pkg+"conanmanifest.txt", "pkg manifest")

	if _, l := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions/r1/packages/pid1/latest",
	}); !strings.Contains(
		l,
		`"revision":"p1"`,
	) {
		t.Errorf("package latest = %s", l)
	}

	if _, s := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions/r1/search",
	}); !strings.Contains(s, `"pid1"`) ||
		!strings.Contains(s, "os=Linux") {
		t.Errorf("packages search = %s", s)
	}

	if _, s := do(t, srv, call{
		method: "GET",
		path:   ref + "/revisions/r2/search",
	}); strings.TrimSpace(s) != "{}" {
		t.Errorf("packages of r2 = %s", s)
	}

	if _, found := do(t, srv, call{
		method: "GET",
		path:   R + "/v2/conans/search?q=hel*",
	}); !strings.Contains(
		found,
		`"hello/1.0@_/_"`,
	) {
		t.Errorf("search = %s", found)
	}

	if _, found := do(t, srv, call{
		method: "GET",
		path:   R + "/v2/conans/search?q=zlib*",
	}); !strings.Contains(
		found,
		`"results":[]`,
	) {
		t.Errorf("empty search = %s", found)
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/conan-local/_/hello/1.0/_/r1/export/conanfile.py",
		},
	); resp.StatusCode != 200 {
		t.Errorf("layout = %d", resp.StatusCode)
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "DELETE",
			path:   ref + "/revisions/r1/packages/pid1/revisions/p1",
		},
	); resp.StatusCode != 200 {
		t.Errorf("delete package revision = %d", resp.StatusCode)
	}

	if resp, _ := do(t, srv, call{
		method: "DELETE",
		path:   ref + "/revisions/r2",
	}); resp.StatusCode != 200 {
		t.Errorf("delete recipe revision = %d", resp.StatusCode)
	}

	for _, deleted := range []string{
		"_/hello/1.0/_/r1/package/pid1/p1",
		"_/hello/1.0/_/r2",
	} {
		if resp, _ := do(t, srv, call{
			method: "GET",
			path:   "/artifactory/api/storage/auto-trashcan/conan-local/" + deleted,
		}); resp.StatusCode != 200 {
			t.Errorf("%s in the trash = %d, want 200", deleted, resp.StatusCode)
		}
	}

	if _, latest := do(t, srv, call{
		method: "GET",
		path:   ref + "/latest",
	}); !strings.Contains(
		latest,
		`"revision":"r1"`,
	) {
		t.Errorf("latest after delete = %s", latest)
	}

	if resp, _ := do(t, srv, call{
		method: "DELETE",
		path:   ref + "/revisions/r9",
	}); resp.StatusCode != 404 {
		t.Errorf("delete missing revision = %d, want 404", resp.StatusCode)
	}

	queries := make(chan url.Values, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case queries <- r.URL.Query():
		default:
		}

		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(upstream.Close)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/conan-remote",
			body:   `{"rclass":"remote","packageType":"conan","url":"` + upstream.URL + `"}`,
		},
	)

	if resp, body := do(t, srv, call{
		method: "GET",
		path:   "/artifactory/api/conan/conan-remote/v2/conans/search?q=" + url.QueryEscape("a&ignorecase=False #b"),
	}); resp.StatusCode != 200 {
		t.Fatalf("remote search = %d %s", resp.StatusCode, body)
	}

	select {
	case q := <-queries:
		if len(q) != 1 || q.Get("q") != "a&ignorecase=False #b" {
			t.Errorf("upstream search query = %v", q)
		}
	default:
		t.Error("the remote search never reached the upstream")
	}
}

func TestConanVirtualMembers(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/conans/cover/1.0/_/_/latest":
			_, _ = w.Write([]byte(`{"revision":"public","time":"2099-01-01T00:00:00Z"}`))
		case "/v2/conans/cover/1.0/_/_/revisions":
			_, _ = w.Write([]byte(`{"revisions":[{"revision":"public","time":"2099-01-01T00:00:00Z"}]}`))
		case "/v2/conans/zlib/1.3/_/_/latest":
			_, _ = w.Write([]byte(`{"revision":"zlib1","time":"2026-01-01T00:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)

	webPage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>maintenance</html>"))
	}))
	t.Cleanup(webPage.Close)

	srv := server(t)

	for _, repo := range []struct {
		name, config string
	}{
		{
			name:   "local-a",
			config: `{"rclass":"local","packageType":"conan"}`,
		},
		{
			name:   "local-b",
			config: `{"rclass":"local","packageType":"conan"}`,
		},
		{
			name:   "public",
			config: `{"rclass":"remote","packageType":"conan","url":"` + upstream.URL + `"}`,
		},
		{
			name:   "broken",
			config: `{"rclass":"remote","packageType":"conan","url":"` + broken.URL + `"}`,
		},
		{
			name:   "web-page",
			config: `{"rclass":"remote","packageType":"conan","url":"` + webPage.URL + `"}`,
		},
		{
			name:   "a-first",
			config: `{"rclass":"virtual","packageType":"conan","repositories":["local-a","local-b","public"]}`,
		},
		{
			name:   "b-first",
			config: `{"rclass":"virtual","packageType":"conan","repositories":["local-b","local-a","public"]}`,
		},
		{
			name:   "nested",
			config: `{"rclass":"virtual","packageType":"conan","repositories":["a-first"]}`,
		},
		{
			name:   "nested-twice",
			config: `{"rclass":"virtual","packageType":"conan","repositories":["nested"]}`,
		},
		{
			name:   "with-broken",
			config: `{"rclass":"virtual","packageType":"conan","repositories":["broken","local-a"]}`,
		},
	} {
		createChecksumRepository(t, srv, repo.name, repo.config)
	}

	for _, upload := range []struct {
		repo, path string
	}{
		{
			repo: "local-a",
			path: "/revisions/first/files/conanfile.py",
		},
		{
			repo: "local-a",
			path: "/revisions/first/files/conanmanifest.txt",
		},
		{
			repo: "local-b",
			path: "/revisions/second/files/conanmanifest.txt",
		},
		{
			repo: "local-b",
			path: "/revisions/first/packages/pid1/revisions/p1/files/conanmanifest.txt",
		},
	} {
		if resp, body := do(t, srv, call{
			method: "PUT",
			path:   "/conan/" + upload.repo + "/v2/conans/cover/1.0/_/_" + upload.path,
			body:   upload.repo + upload.path,
		}); resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload %s to %s = %d %s", upload.path, upload.repo, resp.StatusCode, body)
		}
	}

	const cover = "/v2/conans/cover/1.0/_/_"

	for _, tt := range []struct {
		name, repo, path string
		status           int
		want             string
	}{
		{
			name:   "the first member answers, not the newest revision",
			repo:   "a-first",
			path:   cover + "/latest",
			status: http.StatusOK,
			want:   `{"revision":"first"`,
		},
		{
			name:   "another order gives another member's revision",
			repo:   "b-first",
			path:   cover + "/latest",
			status: http.StatusOK,
			want:   `{"revision":"second"`,
		},
		{
			name:   "a later member answers for a recipe the first ones lack",
			repo:   "a-first",
			path:   "/v2/conans/zlib/1.3/_/_/latest",
			status: http.StatusOK,
			want:   `{"revision":"zlib1"`,
		},
		{
			name:   "a later member answers for a package the first ones lack",
			repo:   "a-first",
			path:   cover + "/revisions/first/packages/pid1/latest",
			status: http.StatusOK,
			want:   `{"revision":"p1"`,
		},
		{
			name:   "a virtual repository in another one",
			repo:   "nested",
			path:   cover + "/latest",
			status: http.StatusOK,
			want:   `{"revision":"first"`,
		},
		{
			name:   "a file two virtual repositories down",
			repo:   "nested-twice",
			path:   cover + "/revisions/first/files/conanfile.py",
			status: http.StatusOK,
			want:   "local-a/revisions/first/files/conanfile.py",
		},
		{
			name:   "a search two virtual repositories down",
			repo:   "nested-twice",
			path:   "/v2/conans/search?q=cover*",
			status: http.StatusOK,
			want:   "cover/1.0@_/_",
		},
		{
			name:   "a missing recipe",
			repo:   "a-first",
			path:   "/v2/conans/missing/1.0/_/_/latest",
			status: http.StatusNotFound,
		},
		{
			name:   "latest of a remote that is down",
			repo:   "broken",
			path:   cover + "/latest",
			status: http.StatusBadGateway,
		},
		{
			name:   "revisions of a remote that is down",
			repo:   "broken",
			path:   cover + "/revisions",
			status: http.StatusBadGateway,
		},
		{
			name:   "packages of a remote that is down",
			repo:   "broken",
			path:   cover + "/revisions/first/search",
			status: http.StatusBadGateway,
		},
		{
			name:   "files of a remote that is down",
			repo:   "broken",
			path:   cover + "/revisions/first/files",
			status: http.StatusBadGateway,
		},
		{
			name:   "a file of a remote that is down",
			repo:   "broken",
			path:   cover + "/revisions/first/files/conanfile.py",
			status: http.StatusBadGateway,
		},
		{
			name:   "a search of a remote that is down",
			repo:   "broken",
			path:   "/v2/conans/search?q=cover*",
			status: http.StatusBadGateway,
		},
		{
			name:   "a remote that answers with a web page",
			repo:   "web-page",
			path:   cover + "/latest",
			status: http.StatusBadGateway,
		},
		{
			name:   "a member has the recipe while another is down",
			repo:   "with-broken",
			path:   cover + "/latest",
			status: http.StatusOK,
			want:   `{"revision":"first"`,
		},
		{
			name:   "a search with results while a member is down",
			repo:   "with-broken",
			path:   "/v2/conans/search?q=cover*",
			status: http.StatusOK,
			want:   "cover/1.0@_/_",
		},
		{
			name:   "no member has the recipe while one is down",
			repo:   "with-broken",
			path:   "/v2/conans/missing/1.0/_/_/latest",
			status: http.StatusBadGateway,
		},
	} {
		if resp, body := do(t, srv, call{
			method: "GET",
			path:   "/conan/" + tt.repo + tt.path,
		}); resp.StatusCode != tt.status || !strings.Contains(body, tt.want) {
			t.Errorf("%s: %d %s, want %d with %q", tt.name, resp.StatusCode, body, tt.status, tt.want)
		}
	}

	_, body := do(t, srv, call{
		method: "GET",
		path:   "/conan/a-first" + cover + "/revisions",
	})

	var listed struct {
		Revisions []struct {
			Revision string `json:"revision"`
		} `json:"revisions"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil {
		t.Fatal(err)
	}

	order := make([]string, 0, len(listed.Revisions))
	for _, r := range listed.Revisions {
		order = append(order, r.Revision)
	}

	if got := strings.Join(order, " "); got != "first second public" {
		t.Errorf("revisions = %s, want them in member order: first second public", got)
	}
}
