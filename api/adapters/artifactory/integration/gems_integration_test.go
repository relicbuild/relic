//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"crypto/md5" //nolint:gosec // Bundler checks the compact index by MD5
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"relic/internal/artifacts/formats/gems"
)

func gemFile(t *testing.T, name, version string) []byte {
	t.Helper()
	return gemFileFor(t, name, version, "ruby")
}

func gemFileFor(t *testing.T, name, version, platform string) []byte {
	t.Helper()

	meta := "--- !ruby/object:Gem::Specification\nname: " + name + "\nversion: !ruby/object:Gem::Version\n  version: " + version +
		"\nplatform: " + platform + "\nauthors:\n- Relic\nsummary: demo\ndependencies:\n- !ruby/object:Gem::Dependency\n  name: rake\n" +
		"  requirement: !ruby/object:Gem::Requirement\n    requirements:\n    - - \">=\"\n      - !ruby/object:Gem::Version\n        version: '13'\n" +
		"  type: :runtime\n  prerelease: false\n"

	var gz bytes.Buffer

	zw := gzip.NewWriter(&gz)
	_, _ = io.WriteString(zw, meta)
	_ = zw.Close()

	var buf bytes.Buffer

	tw := tar.NewWriter(&buf)
	for fname, body := range map[string][]byte{
		"metadata.gz": gz.Bytes(),
		"data.tar.gz": {},
	} {
		_ = tw.WriteHeader(&tar.Header{
			Name: fname,
			Mode: 0o644,
			Size: int64(len(body)),
		})
		_, _ = tw.Write(body)
	}

	_ = tw.Close()

	return buf.Bytes()
}

func TestGemsRepository(t *testing.T) {
	t.Parallel()
	srv := server(t)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/gems-local",
			body:   `{"rclass":"local","packageType":"gems"}`,
		},
	)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/gems",
			body:   `{"rclass":"virtual","packageType":"gems","repositories":["gems-local"],"defaultDeploymentRepo":"gems-local"}`,
		},
	)

	for _, v := range []string{
		"1.0.0",
		"1.1.0",
		"2.0.0.beta1",
	} {
		if resp, body := do(
			t,
			srv,
			call{
				method: "POST",
				path:   "/artifactory/api/gems/gems/api/v1/gems",
				body:   string(gemFile(t, "relic_demo", v)),
			},
		); resp.StatusCode != 200 {
			t.Fatalf("push %s = %d %s", v, resp.StatusCode, body)
		}
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "POST",
			path:   "/artifactory/api/gems/gems/api/v1/gems",
			body:   string(gemFile(t, "relic_demo", "1.0.0")),
		},
	); resp.StatusCode != 409 {
		t.Errorf("repush = %d, want 409", resp.StatusCode)
	}

	if props := storageProps(t, srv, "gems-local/gems/relic_demo-1.1.0.gem"); props["gem.name"][0] != "relic_demo" {
		t.Errorf("properties = %v", props)
	}

	_, versions := do(t, srv, call{
		method: "GET",
		path:   "/artifactory/api/gems/gems/versions",
	})
	if listed := versionsLines(versions); !slices.Equal(listed, []string{
		"relic_demo 1.0.0",
		"relic_demo 1.1.0",
		"relic_demo 2.0.0.beta1",
	}) {
		t.Errorf("versions = %q", versions)
	}

	_, info := do(t, srv, call{
		method: "GET",
		path:   "/artifactory/api/gems/gems/info/relic_demo",
	})
	if !strings.HasPrefix(info, "---\n1.0.0 rake:>= 13|checksum:") {
		t.Errorf("info = %q", info)
	}

	for _, idx := range []struct {
		name    string
		listed  []string
		omitted []string
	}{
		{
			name: "specs.4.8.gz",
			listed: []string{
				"1.0.0",
				"1.1.0",
			},
			omitted: []string{
				"2.0.0.beta1",
			},
		},
		{
			name: "latest_specs.4.8.gz",
			listed: []string{
				"1.1.0",
			},
			omitted: []string{
				"1.0.0",
				"2.0.0.beta1",
			},
		},
		{
			name: "prerelease_specs.4.8.gz",
			listed: []string{
				"2.0.0.beta1",
			},
			omitted: []string{
				"1.0.0",
				"1.1.0",
			},
		},
	} {
		resp, body := do(t, srv, call{
			method: "GET",
			path:   "/artifactory/api/gems/gems/" + idx.name,
		})

		zr, err := gzip.NewReader(strings.NewReader(body))
		if resp.StatusCode != 200 || err != nil {
			t.Fatalf("%s = %d, %v", idx.name, resp.StatusCode, err)
		}

		raw, _ := io.ReadAll(zr)
		if !bytes.HasPrefix(raw, []byte{
			4,
			8,
			'[',
		}) || !bytes.Contains(raw, []byte("relic_demo")) {
			t.Errorf("%s = %q", idx.name, raw)
		}

		for _, v := range idx.listed {
			if !bytes.Contains(raw, []byte(v)) {
				t.Errorf("%s does not list %s: %q", idx.name, v, raw)
			}
		}

		for _, v := range idx.omitted {
			if bytes.Contains(raw, []byte(v)) {
				t.Errorf("%s lists %s: %q", idx.name, v, raw)
			}
		}
	}

	_, rz := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/gems/gems/quick/Marshal.4.8/relic_demo-1.0.0.gemspec.rz",
		},
	)

	zr, err := zlib.NewReader(strings.NewReader(rz))
	if err != nil {
		t.Fatal(err)
	}

	spec, _ := io.ReadAll(zr)
	if !bytes.HasPrefix(spec, []byte{
		4,
		8,
		'u',
		':',
	}) || !bytes.Contains(spec, []byte("Gem::Specification")) ||
		!bytes.Contains(spec, []byte("rake")) {
		t.Errorf("quick spec = %q", spec)
	}

	if resp, got := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/gems/gems/gems/relic_demo-1.0.0.gem",
		},
	); resp.StatusCode != 200 ||
		len(got) == 0 {
		t.Errorf("gem download = %d", resp.StatusCode)
	}

	if _, deps := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/gems/gems/api/v1/dependencies?gems=relic_demo",
		},
	); !strings.Contains(deps, "relic_demo") ||
		!strings.Contains(deps, ">= 13") {
		t.Errorf("dependencies = %q", deps)
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/gems/gems/info/missing",
		},
	); resp.StatusCode != 404 {
		t.Errorf("unknown gem info = %d", resp.StatusCode)
	}

	for _, tc := range []struct {
		platform string
		want     int
	}{
		{
			platform: `"java\ninjected 9.9.9 00"`,
			want:     422,
		},
		{
			platform: "a/b",
			want:     422,
		},
		{
			platform: "x86_64-linux-gnu",
			want:     200,
		},
	} {
		if resp, body := do(t, srv, call{
			method: "POST",
			path:   "/artifactory/api/gems/gems/api/v1/gems",
			body:   string(gemFileFor(t, "relic_native", "1.0.0", tc.platform)),
		}); resp.StatusCode != tc.want {
			t.Errorf("push for platform %s = %d %s, want %d", tc.platform, resp.StatusCode, body, tc.want)
		}
	}

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/gems-local/gems/relic_uploaded-1.0.0.gem",
		body:   string(gemFileFor(t, "relic_uploaded", "1.0.0", `"java\ninjected 9.9.9 00"`)),
	}); resp.StatusCode != 201 {
		t.Fatalf("plain PUT = %d %s", resp.StatusCode, body)
	}

	if _, versions := do(t, srv, call{
		method: "GET",
		path:   "/artifactory/api/gems/gems/versions",
	}); strings.Contains(versions, "injected") || !strings.Contains(versions, "relic_native 1.0.0-x86_64-linux-gnu ") {
		t.Errorf("versions = %q, want relic_native and no injected line", versions)
	}
}

func TestSimultaneousPushesOfOneGemStoreItOnce(t *testing.T) {
	t.Parallel()

	const pushes = 8

	srv := server(t)
	do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/repositories/gems",
		body:   `{"rclass":"local","packageType":"gems"}`,
	})

	var wg sync.WaitGroup

	start := make(chan struct{})
	statuses := make([]int, pushes)

	for i := range pushes {
		gem := string(gemFile(t, "race", "1.0.0")) + strings.Repeat("\x00", 512*i)

		wg.Go(func() {
			<-start

			resp, _ := do(t, srv, call{
				method: "POST",
				path:   "/gems/gems/api/v1/gems",
				body:   gem,
			})
			statuses[i] = resp.StatusCode
		})
	}

	close(start)
	wg.Wait()

	stored := 0

	for _, status := range statuses {
		switch status {
		case http.StatusOK:
			stored++
		case http.StatusConflict:
		default:
			t.Errorf("push = %d, want 200 or 409", status)
		}
	}

	if stored != 1 {
		t.Errorf("%d pushes were stored, want 1", stored)
	}
}

func TestGemsAPIKeyAndYank(t *testing.T) {
	t.Parallel()
	srv := server(t)
	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/repositories/gems",
			body:   `{"rclass":"local","packageType":"gems"}`,
		},
	)

	const api = "/artifactory/api/gems/gems/api/v1/"

	resp, yml := do(t, srv, call{
		method: "GET",
		path:   api + "api_key.yaml",
	})

	key, ok := strings.CutPrefix(strings.TrimSpace(yml), srv.URL+"/artifactory/api/gems/gems: ")
	if resp.StatusCode != 200 || !ok || key == "" || strings.Contains(yml, "rubygems_api_key") ||
		strings.Contains(yml, "password") {
		t.Fatalf("api_key.yaml = %d %q, want a credentials entry for the repository's URL alone", resp.StatusCode, yml)
	}

	if _, native := do(t, srv, call{
		method: "GET",
		path:   "/gems/gems/api/v1/api_key.yaml",
	}); !strings.HasPrefix(native, srv.URL+"/gems/gems: ") {
		t.Errorf("native api_key.yaml = %q", native)
	}

	if _, plain := do(t, srv, call{
		method: "GET",
		path:   api + "api_key",
	}); plain == "" || strings.Contains(plain, " ") {
		t.Errorf("api_key = %q, want a token", plain)
	}

	if resp, body := do(
		t,
		srv,
		call{
			method: "POST",
			path:   api + "gems",
			body:   string(gemFile(t, "yankme", "1.0.0")),
			noAuth: true,
			headers: map[string]string{
				"Authorization": key,
			},
		},
	); resp.StatusCode != 200 {
		t.Fatalf("push with the key = %d %s", resp.StatusCode, body)
	}

	for i, path := range []string{
		api + "gems",
		"/gems/gems/api/v1/gems",
	} {
		if resp, body := do(t, srv, call{
			method: "POST",
			path:   path,
			body:   string(gemFile(t, "rawkey", "1.0."+strconv.Itoa(i))),
			noAuth: true,
			headers: map[string]string{
				"Authorization": strings.TrimPrefix(key, "Bearer "),
			},
		}); resp.StatusCode != 200 {
			t.Errorf("push to %s with the token alone as the key, as gem sends it = %d %s", path, resp.StatusCode, body)
		}
	}

	if resp, _ := do(t, srv, call{
		method: "GET",
		path:   api + "api_key.yaml",
		noAuth: true,
	}); resp.StatusCode != 401 {
		t.Errorf("anonymous api_key.yaml = %d, want 401", resp.StatusCode)
	}

	do(
		t,
		srv,
		call{
			method: "PUT",
			path:   "/artifactory/api/security/users/dev",
			body:   `{"email":"d@example.com","password":"Dev-pass-12345"}`,
		},
	)
	do(
		t,
		srv,
		call{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/dev",
			body:   `{"name":"dev","repo":{"repositories":["gems"],"include-patterns":["**"],"actions":{"users":{"dev":["read","write"]}}}}`,
		},
	)

	yank := func(user string) int {
		c := call{
			method: "DELETE",
			path:   api + "gems/yank",
			body:   "gem_name=yankme&version=1.0.0",
			headers: map[string]string{
				"Content-Type": "application/x-www-form-urlencoded",
			},
		}
		if user != "" {
			c.noAuth = true
			c.headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(user))
		}

		resp, _ := do(t, srv, c)

		return resp.StatusCode
	}
	if got := yank("dev:Dev-pass-12345"); got != 403 {
		t.Errorf("yank without delete permission = %d, want 403", got)
	}

	if got := yank(""); got != 200 {
		t.Errorf("yank = %d, want 200", got)
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/storage/gems/gems/yankme-1.0.0.gem",
		},
	); resp.StatusCode != 404 {
		t.Errorf("yanked gem still stored: %d", resp.StatusCode)
	}

	if _, versions := do(t, srv, call{
		method: "GET",
		path:   "/artifactory/api/gems/gems/versions",
	}); strings.Contains(
		versions,
		"yankme",
	) {
		t.Errorf("yanked gem still indexed:\n%s", versions)
	}
}

func TestGemsInfoFile(t *testing.T) {
	t.Parallel()

	srv := server(t)
	for _, key := range []string{
		"gems-a",
		"gems-b",
	} {
		if resp, body := do(
			t,
			srv,
			call{
				method: "PUT",
				path:   "/artifactory/api/repositories/" + key,
				body:   `{"rclass":"local","packageType":"gems"}`,
			},
		); resp.StatusCode >= 300 {
			t.Fatalf("create %s = %d %s", key, resp.StatusCode, body)
		}
	}

	if resp, body := do(
		t,
		srv,
		call{
			method: "POST",
			path:   "/artifactory/api/gems/gems-a/api/v1/gems",
			body:   string(gemFile(t, "relic_info", "1.2.0")),
		},
	); resp.StatusCode != 200 {
		t.Fatalf("push = %d %s", resp.StatusCode, body)
	}

	if resp, body := do(
		t,
		srv,
		call{
			method: "POST",
			path:   "/artifactory/api/copy/gems-a/gems/relic_info-1.2.0.gem?to=gems-b%2Fgems%2Frelic_info-1.2.0.gem",
		},
	); resp.StatusCode != 200 {
		t.Fatalf("copy = %d %s", resp.StatusCode, body)
	}

	for _, key := range []string{
		"gems-a",
		"gems-b",
	} {
		resp, body := do(t, srv, call{
			method: "GET",
			path:   "/artifactory/api/storage/" + key + "/info/relic_info",
		})

		var info struct {
			Repo, Path string
			Checksums  struct {
				SHA256 string
			}
		}

		_ = json.Unmarshal([]byte(body), &info)
		if resp.StatusCode != 200 || info.Repo != key || info.Path != "/info/relic_info" ||
			len(info.Checksums.SHA256) != 64 {
			t.Errorf("%s storage info = %d %s", key, resp.StatusCode, body)
		}

		if resp, body := do(
			t,
			srv,
			call{
				method: "GET",
				path:   "/artifactory/" + key + "/info/relic_info",
			},
		); resp.StatusCode != 200 ||
			!strings.Contains(body, "1.2.0 ") {
			t.Errorf("%s download = %d %q", key, resp.StatusCode, body)
		}
	}

	if resp, _ := do(
		t,
		srv,
		call{
			method: "GET",
			path:   "/artifactory/api/storage/gems-b/info/missing",
		},
	); resp.StatusCode != 404 {
		t.Errorf("unknown gem = %d", resp.StatusCode)
	}
}

func TestGemsThroughARemote(t *testing.T) {
	t.Parallel()

	upstreamSpecs, err := gems.SpecsIndex([]gems.Spec{
		{
			Name:     "rack",
			Version:  "3.1.8",
			Platform: "ruby",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	rack := gemFile(t, "rack", "3.1.8")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions":
			_, _ = io.WriteString(
				w,
				"created_at: 2026-01-01T00:00:00Z\n---\nrack 3.1.8 0123456789abcdef0123456789abcdef\n",
			)
		case "/info/rack":
			_, _ = io.WriteString(w, "---\n3.1.8 |checksum:00\n")
		case "/specs.4.8.gz", "/latest_specs.4.8.gz":
			_, _ = w.Write(upstreamSpecs)
		case "/gems/rack-3.1.8.gem":
			_, _ = w.Write(rack)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)
	for key, body := range map[string]string{
		"gems-local":  `{"rclass":"local","packageType":"gems"}`,
		"gems-remote": `{"rclass":"remote","packageType":"gems","url":"` + upstream.URL + `"}`,
	} {
		if resp, got := do(t, srv, call{
			method: "PUT",
			path:   "/artifactory/api/repositories/" + key,
			body:   body,
		}); resp.StatusCode >= 300 {
			t.Fatalf("create %s = %d %s", key, resp.StatusCode, got)
		}
	}

	if resp, got := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/repositories/gems",
		body: `{"rclass":"virtual","packageType":"gems","repositories":["gems-local","gems-remote"],` +
			`"defaultDeploymentRepo":"gems-local"}`,
	}); resp.StatusCode >= 300 {
		t.Fatalf("create gems = %d %s", resp.StatusCode, got)
	}

	if resp, got := do(t, srv, call{
		method: "POST",
		path:   "/gems/gems/api/v1/gems",
		body:   string(gemFile(t, "relic_app", "1.0.0")),
	}); resp.StatusCode != 200 {
		t.Fatalf("push = %d %s", resp.StatusCode, got)
	}

	for _, repo := range []string{
		"gems",
		"gems-remote",
	} {
		for _, method := range []string{
			"HEAD",
			"GET",
		} {
			if resp, _ := do(t, srv, call{
				method: method,
				path:   "/gems/" + repo + "/",
			}); resp.StatusCode != 200 {
				t.Errorf("%s /gems/%s/ = %d, want 200, which makes RubyGems use the compact index", method, repo,
					resp.StatusCode)
			}
		}
	}

	for _, tc := range []struct {
		repo           string
		listed, absent []string
	}{
		{
			repo: "gems",
			listed: []string{
				"rack",
				"relic_app",
			},
		},
		{
			repo: "gems-remote",
			listed: []string{
				"rack",
			},
			absent: []string{
				"relic_app",
			},
		},
		{
			repo: "gems-local",
			listed: []string{
				"relic_app",
			},
			absent: []string{
				"rack",
			},
		},
	} {
		resp, body := do(t, srv, call{
			method: "GET",
			path:   "/gems/" + tc.repo + "/specs.4.8.gz",
		})

		zr, err := gzip.NewReader(strings.NewReader(body))
		if resp.StatusCode != 200 || err != nil {
			t.Fatalf("%s specs.4.8.gz = %d %v", tc.repo, resp.StatusCode, err)
		}

		raw, _ := io.ReadAll(zr)
		for _, name := range tc.listed {
			if !bytes.Contains(raw, []byte(name)) {
				t.Errorf("%s specs.4.8.gz = %q, want %s", tc.repo, raw, name)
			}
		}

		for _, name := range tc.absent {
			if bytes.Contains(raw, []byte(name)) {
				t.Errorf("%s specs.4.8.gz = %q, want no %s", tc.repo, raw, name)
			}
		}
	}

	if resp, got := do(t, srv, call{
		method: "GET",
		path:   "/gems/gems/info/rack",
	}); resp.StatusCode != 200 || !strings.Contains(got, "3.1.8 ") {
		t.Errorf("info/rack = %d %q", resp.StatusCode, got)
	}

	if resp, got := do(t, srv, call{
		method: "GET",
		path:   "/gems/gems/gems/rack-3.1.8.gem",
	}); resp.StatusCode != 200 || got != string(rack) {
		t.Errorf("rack download through the virtual = %d", resp.StatusCode)
	}
}

func versionsLines(versions string) []string {
	_, lines, _ := strings.Cut(versions, "---\n")

	var listed []string

	for line := range strings.Lines(lines) {
		if fields := strings.Fields(line); len(fields) == 3 {
			listed = append(listed, fields[0]+" "+fields[1])
		}
	}

	return listed
}

type bundlerIndexFile struct {
	path, content, etag string
}

func (f *bundlerIndexFile) update(t *testing.T, srv *httptest.Server) []int {
	t.Helper()

	fetch := func(ranged bool) (reply, string) {
		headers := map[string]string{}
		if f.etag != "" {
			headers["If-None-Match"] = f.etag
		}

		if ranged {
			headers["Range"] = "bytes=" + strconv.Itoa(len(f.content)-1) + "-"
		}

		return do(t, srv, call{
			method:  "GET",
			path:    f.path,
			headers: headers,
		})
	}
	keep := func(resp reply, content string) bool {
		digest := sha256.Sum256([]byte(content))
		if resp.Header.Get("Repr-Digest") != "sha-256=:"+base64.StdEncoding.EncodeToString(digest[:])+":" {
			return false
		}

		md5Sum := md5.Sum([]byte(content)) //nolint:gosec // Bundler checks the compact index by MD5
		if etag := resp.Header.Get("ETag"); etag != `"`+hex.EncodeToString(md5Sum[:])+`"` {
			t.Errorf("ETag of %s = %s, want its MD5, which older Bundler versions check", f.path, etag)
		}

		f.content, f.etag = content, resp.Header.Get("ETag")

		return true
	}

	var statuses []int

	if f.content != "" {
		resp, body := fetch(true)
		statuses = append(statuses, resp.StatusCode)

		if resp.StatusCode == http.StatusNotModified ||
			resp.StatusCode == http.StatusPartialContent && keep(resp, f.content+body[1:]) {
			return statuses
		}
	}

	resp, body := fetch(false)
	statuses = append(statuses, resp.StatusCode)

	if resp.StatusCode != http.StatusOK || !keep(resp, body) {
		t.Errorf("%s = %d %v, want 200 with the digest of the body", f.path, resp.StatusCode, resp.Header)
	}

	return statuses
}

func TestBundlerUpdatesItsCopyOfTheGemIndex(t *testing.T) {
	t.Parallel()

	var rackVersions atomic.Int32

	rackVersions.Store(1)

	rackInfo := func() string {
		info := "---\n"
		for i := range rackVersions.Load() {
			info += "3." + strconv.Itoa(int(i)) + " |checksum:" + strings.Repeat("0", 64) + "\n"
		}

		return info
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/versions":
			_, _ = io.WriteString(w, "created_at: 2026-01-01T00:00:00Z\n---\n")

			for i := range rackVersions.Load() {
				_, _ = io.WriteString(w, "rack 3."+strconv.Itoa(int(i))+" 0123456789abcdef0123456789abcdef\n")
			}
		case "/info/rack":
			_, _ = io.WriteString(w, rackInfo())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	for _, repo := range []struct {
		name, config string
	}{
		{
			name:   "gems-local",
			config: `{"rclass":"local","packageType":"gems"}`,
		},
		{
			name: "gems-remote",
			config: `{"rclass":"remote","packageType":"gems","storeArtifactsLocally":false,"url":"` +
				upstream.URL + `"}`,
		},
		{
			name:   "gems",
			config: `{"rclass":"virtual","packageType":"gems","repositories":["gems-local","gems-remote"]}`,
		},
	} {
		createChecksumRepository(t, srv, repo.name, repo.config)
	}

	push := func(name, version string) {
		if resp, body := do(t, srv, call{
			method: "POST",
			path:   "/gems/gems-local/api/v1/gems",
			body:   string(gemFile(t, name, version)),
		}); resp.StatusCode != http.StatusOK {
			t.Fatalf("push %s %s = %d %s", name, version, resp.StatusCode, body)
		}
	}

	push("zebra", "1.0.0")

	copies := map[string]*bundlerIndexFile{}
	for _, path := range []string{
		"gems-local/versions",
		"gems-local/info/zebra",
		"gems-remote/versions",
		"gems-remote/info/rack",
		"gems/versions",
		"gems/info/rack",
	} {
		copies[path] = &bundlerIndexFile{
			path: "/gems/" + path,
		}

		if got := copies[path].update(t, srv); !slices.Equal(got, []int{
			http.StatusOK,
		}) {
			t.Fatalf("first update of %s = %v, want 200", path, got)
		}
	}

	unchanged := []int{
		http.StatusNotModified,
	}
	appended := []int{
		http.StatusPartialContent,
	}
	replaced := []int{
		http.StatusPartialContent,
		http.StatusOK,
	}

	refetched := []int{
		http.StatusRequestedRangeNotSatisfiable,
		http.StatusOK,
	}

	for _, step := range []struct {
		name   string
		change func()
		want   map[string][]int
	}{
		{
			name:   "nothing",
			change: func() {},
			want: map[string][]int{
				"gems-local/versions":   unchanged,
				"gems-local/info/zebra": unchanged,
				"gems-remote/versions":  unchanged,
				"gems-remote/info/rack": unchanged,
				"gems/versions":         unchanged,
				"gems/info/rack":        unchanged,
			},
		},
		{
			name: "a new version upstream",
			change: func() {
				rackVersions.Add(1)
			},
			want: map[string][]int{
				"gems-local/versions":   unchanged,
				"gems-remote/versions":  appended,
				"gems-remote/info/rack": appended,
				"gems/versions":         appended,
				"gems/info/rack":        appended,
			},
		},
		{
			name: "a new gem that sorts before the others",
			change: func() {
				push("aardvark", "1.0.0")
			},
			want: map[string][]int{
				"gems-local/versions":   appended,
				"gems-local/info/zebra": unchanged,
				"gems-remote/versions":  unchanged,
				"gems/versions":         replaced,
			},
		},
		{
			name: "an older version of a gem",
			change: func() {
				push("zebra", "0.9.0")
			},
			want: map[string][]int{
				"gems-local/versions":   appended,
				"gems-local/info/zebra": appended,
				"gems/versions":         replaced,
			},
		},
		{
			name: "a deleted version",
			change: func() {
				if resp, body := do(t, srv, call{
					method: "DELETE",
					path:   "/gems/gems-local/api/v1/gems/yank?gem_name=zebra&version=1.0.0",
				}); resp.StatusCode != http.StatusOK {
					t.Fatalf("yank = %d %s", resp.StatusCode, body)
				}
			},
			want: map[string][]int{
				"gems-local/versions":   refetched,
				"gems-local/info/zebra": refetched,
				"gems/versions":         refetched,
			},
		},
		{
			name: "a local version of an upstream gem",
			change: func() {
				push("rack", "9.0.0")
			},
			want: map[string][]int{
				"gems-local/versions":  appended,
				"gems-remote/versions": unchanged,
				"gems/versions":        appended,
				"gems/info/rack":       replaced,
			},
		},
	} {
		step.change()

		for path, want := range step.want {
			if got := copies[path].update(t, srv); !slices.Equal(got, want) {
				t.Errorf("after %s, the update of %s = %v, want %v", step.name, path, got, want)
			}

			if _, served := do(t, srv, call{
				method: "GET",
				path:   "/gems/" + path,
			}); copies[path].content != served {
				t.Errorf("after %s, the copy of %s = %q, want %q", step.name, path, copies[path].content, served)
			}
		}
	}

	for repo, gem := range map[string]string{
		"gems-local": "zebra",
		"gems":       "rack",
	} {
		_, info := do(t, srv, call{
			method: "GET",
			path:   "/gems/" + repo + "/info/" + gem,
		})

		infoSum := md5.Sum([]byte(info)) //nolint:gosec // the index lists MD5 checksums
		checksum := ""

		for line := range strings.Lines(copies[repo+"/versions"].content) {
			if fields := strings.Fields(line); len(fields) == 3 && fields[0] == gem {
				checksum = fields[2]
			}
		}

		if want := hex.EncodeToString(infoSum[:]); checksum != want {
			t.Errorf("checksum of %s in the last line of %s/versions = %s, want that of its info file, %s", gem, repo,
				checksum, want)
		}
	}

	resp, body := do(t, srv, call{
		method: "HEAD",
		path:   "/gems/gems/versions",
	})
	if resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("Accept-Ranges") != "bytes" ||
		resp.Header.Get("Content-Length") != strconv.Itoa(len(copies["gems/versions"].content)) {
		t.Errorf("HEAD versions = %d %v", resp.StatusCode, resp.Header)
	}
}
