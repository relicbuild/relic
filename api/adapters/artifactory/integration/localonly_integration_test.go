//go:build integration

package integration

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/artifacts/formats/alpine"
	"relic/internal/artifacts/formats/gems"
	"relic/internal/artifacts/formats/rpm"
)

type localOnlyList struct {
	path        string
	own, others string
	read        func(t *testing.T, body string) string
}

func TestLocalOnlyNamesOfEveryType(t *testing.T) {
	t.Parallel()

	const (
		sha       = "0123456789012345678901234567890123456789"
		ownHash   = "0c0rn6fi03mg88dfq7f7rfxrk8pyi7gv"
		otherHash = "1c0rn6fi03mg88dfq7f7rfxrk8pyi7gv"
	)

	manifest := func(layer string) string {
		return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":` +
			`"application/vnd.oci.image.config.v1+json","digest":"sha256:` + sha256Hex("{}") + `","size":2},"layers":[{"mediaType":` +
			`"application/vnd.oci.image.layer.v1.tar","digest":"sha256:` + sha256Hex(layer) + `","size":` + fmt.Sprint(len(layer)) + `}]}`
	}

	acmePackage := string(nupkg(t, "Acme.Core", "1.0.0"))

	crate := func(name string) string {
		return fmt.Sprintf(
			`{"name":%q,"vers":"1.0.0","deps":[],"cksum":%q,"features":{},"yanked":false}`+"\n",
			name,
			sha256Hex(name),
		)
	}

	specs, err := gems.SpecsIndex([]gems.Spec{
		{
			Name:     "acme",
			Version:  "1.0.0",
			Platform: "ruby",
		},
		{
			Name:     "rack",
			Version:  "3.0.0",
			Platform: "ruby",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	apkIndex, err := alpine.Index([]string{
		"P:acme\nV:1.0-r0\nA:x86_64\n",
		"P:curl\nV:8.0-r0\nA:x86_64\n",
	}, "upstream", nil, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	repodata, err := rpm.Build([]rpm.Entry{
		{
			Package: rpm.Package{
				Name:    "acme",
				Arch:    "noarch",
				Version: "1.0",
				Release: "1",
			},
			Location: "Packages/acme-1.0-1.noarch.rpm",
			SHA256:   sha256Hex("acme rpm"),
		},
		{
			Package: rpm.Package{
				Name:    "curl",
				Arch:    "noarch",
				Version: "8.0",
				Release: "1",
			},
			Location: "Packages/curl-8.0-1.noarch.rpm",
			SHA256:   sha256Hex("curl rpm"),
		},
	}, nil, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	rpmFiles := map[string]string{
		"/Packages/acme-1.0-1.noarch.rpm": "acme rpm",
		"/Packages/curl-8.0-1.noarch.rpm": "curl rpm",
	}
	for name, body := range repodata {
		rpmFiles["/repodata/"+name] = string(body)
	}

	for _, tt := range []struct {
		format      string
		packageType string
		pattern     string
		upstream    map[string]string
		own, others []string
		lists       []localOnlyList
		asksForName bool
	}{
		{
			format:  "nuget",
			pattern: "Acme.*",
			upstream: map[string]string{
				"/flatcontainer/acme.core/index.json":                  `{"versions":["1.0.0"]}`,
				"/flatcontainer/acme.core/1.0.0/acme.core.1.0.0.nupkg": acmePackage,
				"/acme.core/acme.core.1.0.0.nupkg":                     acmePackage,
				"/flatcontainer/serilog/index.json":                    `{"versions":["1.0.0"]}`,
				"/flatcontainer/serilog/1.0.0/serilog.1.0.0.nupkg":     string(nupkg(t, "Serilog", "1.0.0")),
				"/index.json": `{"resources":[{"@id":"{upstream}/query","@type":"SearchQueryService"},` +
					`{"@id":"{upstream}/vulnerabilities","@type":"VulnerabilityInfo/6.7.0"}]}`,
				"/vulnerabilities": `[{"@name":"base","@id":"{upstream}/base.json","@updated":"2026-01-01T00:00:00Z"}]`,
				"/base.json": `{"acme.core":[{"url":"https://example.com/a","severity":2,"versions":"(, 2.0.0)"}],` +
					`"serilog":[{"url":"https://example.com/b","severity":2,"versions":"(, 2.0.0)"}]}`,
				"/query": `{"totalHits":2,"data":[{"id":"Acme.Core","versions":[{"version":"1.0.0"}]},{"id":"Serilog","versions":[{"version":"1.0.0"}]}]}`,
			},
			own: []string{
				"/artifactory/api/nuget/v3/{repo}/flatcontainer/acme.core/index.json",
				"/artifactory/api/nuget/v3/{repo}/flatcontainer/acme.core/1.0.0/acme.core.1.0.0.nupkg",
				"/artifactory/{repo}/acme.core/acme.core.1.0.0.nupkg",
			},
			others: []string{
				"/artifactory/api/nuget/v3/{repo}/flatcontainer/serilog/index.json",
				"/artifactory/api/nuget/v3/{repo}/flatcontainer/serilog/1.0.0/serilog.1.0.0.nupkg",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/api/nuget/v3/{repo}/query?q=",
					own:    "Acme.Core",
					others: "Serilog",
				},
				{
					path:   "/artifactory/api/nuget/v3/{repo}/vulnerabilities/" + sha256Hex("public\x00base")[:16] + ".json",
					own:    "acme.core",
					others: "serilog",
				},
			},
		},
		{
			format:  "cargo",
			pattern: "acme-*",
			upstream: map[string]string{
				"/config.json":                            `{"dl":"{upstream}/dl"}`,
				"/ac/me/acme_core":                        crate("acme_core"),
				"/dl/acme_core/1.0.0/download":            "acme_core",
				"/crates/acme_core/acme_core-1.0.0.crate": "acme_core",
				"/se/rd/serde":                            crate("serde"),
				"/dl/serde/1.0.0/download":                "serde",
			},
			own: []string{
				"/artifactory/api/cargo/{repo}/index/ac/me/acme_core",
				"/artifactory/api/cargo/{repo}/v1/crates/acme_core/1.0.0/download",
				"/artifactory/{repo}/crates/acme_core/acme_core-1.0.0.crate",
			},
			others: []string{
				"/artifactory/api/cargo/{repo}/index/se/rd/serde",
				"/artifactory/api/cargo/{repo}/v1/crates/serde/1.0.0/download",
			},
		},
		{
			format:      "rubygems",
			packageType: "gems",
			pattern:     "acme",
			upstream: map[string]string{
				"/info/acme":    "---\n1.0.0 |checksum:" + sha256Hex("acme") + "\n",
				"/info/rack":    "---\n3.0.0 |checksum:" + sha256Hex("rack") + "\n",
				"/versions":     "created_at: 2026-01-01T00:00:00Z\n---\nacme 1.0.0 aa\nrack 3.0.0 bb\n",
				"/specs.4.8.gz": string(specs),
				"/quick/Marshal.4.8/acme-1.0.0.gemspec.rz": "acme spec",
				"/quick/Marshal.4.8/rack-3.0.0.gemspec.rz": "rack spec",
				"/gems/acme-1.0.0.gem":                     "acme",
				"/gems/acme-1.0.0-x86_64-linux.gem":        "acme for Linux",
				"/gems/acme-tools-1.0.0.gem":               "acme-tools",
				"/gems/rack-3.0.0.gem":                     "rack",
			},
			own: []string{
				"/artifactory/api/gems/{repo}/info/acme",
				"/artifactory/api/gems/{repo}/gems/acme-1.0.0.gem",
				"/artifactory/api/gems/{repo}/gems/acme-1.0.0-x86_64-linux.gem",
				"/artifactory/api/gems/{repo}/quick/Marshal.4.8/acme-1.0.0.gemspec.rz",
				"/artifactory/{repo}/gems/acme-1.0.0.gem",
			},
			others: []string{
				"/artifactory/api/gems/{repo}/info/rack",
				"/artifactory/api/gems/{repo}/gems/rack-3.0.0.gem",
				"/artifactory/api/gems/{repo}/gems/acme-tools-1.0.0.gem",
				"/artifactory/api/gems/{repo}/quick/Marshal.4.8/rack-3.0.0.gemspec.rz",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/api/gems/{repo}/versions",
					own:    "acme 1.0.0",
					others: "rack 3.0.0",
				},
				{
					path:   "/artifactory/api/gems/{repo}/specs.4.8.gz",
					own:    "acme",
					others: "rack",
					read:   gunzippedText,
				},
			},
		},
		{
			format:  "conan",
			pattern: "acme",
			upstream: map[string]string{
				"/v2/conans/acme/1.0/_/_/latest":                          `{"revision":"r1","time":"2026-01-01T00:00:00Z"}`,
				"/v2/conans/acme/1.0/_/_/revisions":                       `{"revisions":[{"revision":"r1","time":"2026-01-01T00:00:00Z"}]}`,
				"/v2/conans/acme/1.0/_/_/revisions/r1/files":              `{"files":{"conanfile.py":{}}}`,
				"/v2/conans/acme/1.0/_/_/revisions/r1/files/conanfile.py": "acme recipe",
				"/_/acme/1.0/_/r1/export/conanfile.py":                    "acme recipe",
				"/v2/conans/zlib/1.3/_/_/latest":                          `{"revision":"r1","time":"2026-01-01T00:00:00Z"}`,
				"/v2/conans/zlib/1.3/_/_/revisions/r1/files/conanfile.py": "zlib recipe",
				"/v2/conans/search":                                       `{"results":["acme/1.0","zlib/1.3"]}`,
			},
			own: []string{
				"/artifactory/api/conan/{repo}/v2/conans/acme/1.0/_/_/latest",
				"/artifactory/api/conan/{repo}/v2/conans/acme/1.0/_/_/revisions",
				"/artifactory/api/conan/{repo}/v2/conans/acme/1.0/_/_/revisions/r1/files",
				"/artifactory/api/conan/{repo}/v2/conans/acme/1.0/_/_/revisions/r1/files/conanfile.py",
				"/artifactory/{repo}/_/acme/1.0/_/r1/export/conanfile.py",
			},
			others: []string{
				"/artifactory/api/conan/{repo}/v2/conans/zlib/1.3/_/_/latest",
				"/artifactory/api/conan/{repo}/v2/conans/zlib/1.3/_/_/revisions/r1/files/conanfile.py",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/api/conan/{repo}/v2/conans/search?q=*",
					own:    "acme/1.0",
					others: "zlib/1.3",
				},
			},
		},
		{
			format:  "terraform",
			pattern: "acme/**",
			upstream: map[string]string{
				"/v1/providers/acme/cloud/versions":          `{"versions":[{"version":"1.0.0","platforms":[{"os":"linux","arch":"amd64"}]}]}`,
				"/v1/providers/hashicorp/random/versions":    `{"versions":[{"version":"3.0.0","platforms":[{"os":"linux","arch":"amd64"}]}]}`,
				"/v1/modules/acme/network/aws/versions":      `{"modules":[{"versions":[{"version":"1.0.0"}]}]}`,
				"/v1/modules/cloudposse/label/null/versions": `{"modules":[{"versions":[{"version":"0.25.0"}]}]}`,
			},
			own: []string{
				"/artifactory/api/terraform/{repo}/providers/127.0.0.1/acme/cloud/index.json",
			},
			others: []string{
				"/artifactory/api/terraform/{repo}/providers/127.0.0.1/hashicorp/random/index.json",
			},
			lists: []localOnlyList{
				{
					path: "/artifactory/api/terraform/v1/modules/{repo}__acme/network/aws/versions",
					own:  `"1.0.0"`,
				},
				{
					path:   "/artifactory/api/terraform/v1/modules/{repo}__cloudposse/label/null/versions",
					others: `"0.25.0"`,
				},
			},
		},
		{
			format:      "huggingface",
			packageType: "huggingfaceml",
			pattern:     "acme/*",
			upstream: map[string]string{
				"/api/models/Acme/bert/revision/main":          `{"id":"Acme/bert","sha":"` + sha + `","siblings":[{"rfilename":"config.json"}]}`,
				"/api/models/Acme/bert/refs":                   `{"branches":[]}`,
				"/api/models/Acme/bert/commits/main":           `[]`,
				"/Acme/bert/resolve/" + sha + "/config.json":   "{}",
				"/models/Acme/bert/" + sha + "/config.json":    "{}",
				"/api/models/google/bert/revision/main":        `{"id":"google/bert","sha":"` + sha + `","siblings":[{"rfilename":"config.json"}]}`,
				"/google/bert/resolve/" + sha + "/config.json": "{}",
			},
			own: []string{
				"/artifactory/api/huggingfaceml/{repo}/api/models/Acme/bert/revision/main",
				"/artifactory/api/huggingfaceml/{repo}/api/models/Acme/bert/refs",
				"/artifactory/api/huggingfaceml/{repo}/api/models/Acme/bert/commits/main",
				"/artifactory/api/huggingfaceml/{repo}/Acme/bert/resolve/main/config.json",
				"/artifactory/{repo}/models/Acme/bert/" + sha + "/config.json",
			},
			others: []string{
				"/artifactory/api/huggingfaceml/{repo}/api/models/google/bert/revision/main",
				"/artifactory/api/huggingfaceml/{repo}/google/bert/resolve/main/config.json",
			},
		},
		{
			format:  "docker",
			pattern: "acme/*",
			upstream: map[string]string{
				"/v2/":                       "{}",
				"/v2/acme/app/manifests/1.0": manifest("acme layer"),
				"/v2/acme/app/blobs/sha256:" + sha256Hex("acme layer"):         "acme layer",
				"/v2/library/alpine/manifests/3.20":                            manifest("alpine layer"),
				"/v2/library/alpine/blobs/sha256:" + sha256Hex("alpine layer"): "alpine layer",
			},
			own: []string{
				"/artifactory/api/docker/{repo}/v2/acme/app/manifests/1.0",
				"/artifactory/api/docker/{repo}/v2/acme/app/blobs/sha256:" + sha256Hex("acme layer"),
			},
			others: []string{
				"/artifactory/api/docker/{repo}/v2/library/alpine/manifests/3.20",
				"/artifactory/api/docker/{repo}/v2/library/alpine/blobs/sha256:" + sha256Hex("alpine layer"),
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/api/docker/{repo}/v2/_catalog",
					own:    "acme/app",
					others: "library/alpine",
				},
			},
		},
		{
			format:  "helm",
			pattern: "acme",
			upstream: map[string]string{
				"/index.yaml": "apiVersion: v1\nentries:\n" +
					"  acme:\n  - {name: acme, version: 1.0.0, urls: [acme-1.0.0.tgz]}\n" +
					"  nginx:\n  - {name: nginx, version: 2.0.0, urls: [nginx-2.0.0.tgz]}\n",
				"/acme-1.0.0.tgz":       "acme chart",
				"/acme-tools-1.0.0.tgz": "acme-tools chart",
				"/nginx-2.0.0.tgz":      "nginx chart",
			},
			own: []string{
				"/artifactory/{repo}/acme-1.0.0.tgz",
				"/artifactory/api/helm/{repo}/acme-1.0.0.tgz",
			},
			others: []string{
				"/artifactory/{repo}/nginx-2.0.0.tgz",
				"/artifactory/{repo}/acme-tools-1.0.0.tgz",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/{repo}/index.yaml",
					own:    "acme",
					others: "nginx",
				},
			},
		},
		{
			format:  "debian",
			pattern: "acme",
			upstream: map[string]string{
				"/dists/stable/Release": "Components: main\nArchitectures: amd64\n",
				"/dists/stable/main/binary-amd64/Packages": "Package: acme\nVersion: 1.0\nArchitecture: amd64\nFilename: pool/main/a/acme_1.0_amd64.deb\n\n" +
					"Package: curl\nVersion: 8.0\nArchitecture: amd64\nFilename: pool/main/c/curl_8.0_amd64.deb\n",
				"/pool/main/a/acme_1.0_amd64.deb": "acme deb",
				"/pool/main/c/curl_8.0_amd64.deb": "curl deb",
			},
			own: []string{
				"/artifactory/{repo}/pool/main/a/acme_1.0_amd64.deb",
			},
			others: []string{
				"/artifactory/{repo}/pool/main/c/curl_8.0_amd64.deb",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/{repo}/dists/stable/main/binary-amd64/Packages",
					own:    "Package: acme",
					others: "Package: curl",
				},
			},
		},
		{
			format:   "rpm",
			pattern:  "acme",
			upstream: rpmFiles,
			own: []string{
				"/artifactory/{repo}/Packages/acme-1.0-1.noarch.rpm",
			},
			others: []string{
				"/artifactory/{repo}/Packages/curl-8.0-1.noarch.rpm",
			},
		},
		{
			format:  "alpine",
			pattern: "acme",
			upstream: map[string]string{
				"/v3.20/main/x86_64/APKINDEX.tar.gz": string(apkIndex),
				"/v3.20/main/x86_64/acme-1.0-r0.apk": "acme apk",
				"/v3.20/main/x86_64/curl-8.0-r0.apk": "curl apk",
			},
			own: []string{
				"/artifactory/{repo}/v3.20/main/x86_64/acme-1.0-r0.apk",
			},
			others: []string{
				"/artifactory/{repo}/v3.20/main/x86_64/curl-8.0-r0.apk",
			},
			lists: []localOnlyList{
				{
					path:   "/artifactory/{repo}/v3.20/main/x86_64/APKINDEX.tar.gz",
					own:    "P:acme",
					others: "P:curl",
					read: func(t *testing.T, body string) string {
						t.Helper()

						stanzas, err := alpine.Stanzas(strings.NewReader(body))
						if err != nil {
							t.Fatal(err)
						}

						return strings.Join(stanzas, "\n")
					},
				},
			},
		},
		{
			format:  "nix",
			pattern: "acme",
			upstream: map[string]string{
				"/" + ownHash + ".narinfo":   "StorePath: /nix/store/" + ownHash + "-acme-1.0\nURL: nar/a.nar.xz\n",
				"/" + otherHash + ".narinfo": "StorePath: /nix/store/" + otherHash + "-acme-tools-1.0\nURL: nar/b.nar.xz\n",
			},
			own: []string{
				"/artifactory/api/nix/{repo}/" + ownHash + ".narinfo",
			},
			others: []string{
				"/artifactory/api/nix/{repo}/" + otherHash + ".narinfo",
			},
			asksForName: true,
		},
		{
			format:      "gomod",
			packageType: "go",
			pattern:     "github.com/Acme/**",
			upstream: map[string]string{
				"/github.com/!acme/lib/@v/list":               "v1.0.0\n",
				"/github.com/!acme/lib/@v/main.info":          `{"Version":"v1.0.0"}`,
				"/github.com/!acme/lib/@v/v1.1.0-!r!c1.info":  `{"Version":"v1.1.0-RC1"}`,
				"/github.com/!acme/lib/@v/v1.1.0-!r!c1.zip":   "zip",
				"/github.com/google/uuid/@v/list":             "v1.0.0\n",
				"/github.com/google/uuid/@v/v1.1.0-!r!c1.zip": "zip",
			},
			own: []string{
				"/artifactory/api/go/{repo}/github.com/!acme/lib/@v/list",
				"/artifactory/{repo}/github.com/!acme/lib/@v/list",
				"/artifactory/api/go/{repo}/github.com/!acme/lib/@v/main.info",
				"/artifactory/{repo}/github.com/!acme/lib/@v/main.info",
				"/artifactory/api/go/{repo}/github.com/!acme/lib/@v/v1.1.0-!r!c1.info",
				"/artifactory/api/go/{repo}/github.com/!acme/lib/@v/v1.1.0-!r!c1.zip",
			},
			others: []string{
				"/artifactory/api/go/{repo}/github.com/google/uuid/@v/list",
				"/artifactory/api/go/{repo}/github.com/google/uuid/@v/v1.1.0-!r!c1.zip",
			},
		},
		{
			format:  "pypi",
			pattern: "Acme_*",
			upstream: map[string]string{
				"/packages/acme-tools-1.0.tar.gz": "acme",
				"/packages/requests-2.0.tar.gz":   "requests",
			},
			own: []string{
				"/artifactory/{repo}/packages/acme-tools-1.0.tar.gz",
			},
			others: []string{
				"/artifactory/{repo}/packages/requests-2.0.tar.gz",
			},
		},
	} {
		t.Run(tt.format, func(t *testing.T) {
			t.Parallel()

			var (
				asked    atomic.Int32
				upstream *httptest.Server
			)

			upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)

				body, ok := tt.upstream[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}

				if strings.Contains(r.URL.Path, "/manifests/") {
					w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				}

				_, _ = io.WriteString(w, strings.ReplaceAll(body, "{upstream}", upstream.URL))
			}))
			t.Cleanup(upstream.Close)

			srv := server(t)

			packageType := tt.packageType
			if packageType == "" {
				packageType = tt.format
			}

			createChecksumRepository(t, srv, "public", fmt.Sprintf(
				`{"rclass":"remote","packageType":%q,"url":%q}`, packageType, upstream.URL,
			))
			createChecksumRepository(t, srv, "open", fmt.Sprintf(
				`{"rclass":"virtual","packageType":%q,"repositories":["public"]}`, packageType,
			))

			kept, err := json.Marshal(map[string]any{
				"name":   "kept",
				"class":  "REPOSITORY_CLASS_VIRTUAL",
				"format": "FORMAT_" + strings.ToUpper(tt.format),
				"virtual": map[string]any{
					"members": []string{
						"open",
					},
					"localOnlyPatterns": []string{
						tt.pattern,
					},
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			if resp, body := do(t, srv, call{
				method: http.MethodPost,
				path:   "/api/v1/repositories",
				body:   string(kept),
				headers: map[string]string{
					"Content-Type": "application/json",
				},
			}); resp.StatusCode >= 300 {
				t.Fatalf("create kept = %d %s", resp.StatusCode, body)
			}

			get := func(repo, path string) (int, string) {
				resp, body := do(t, srv, call{
					method: http.MethodGet,
					path:   strings.ReplaceAll(path, "{repo}", repo),
				})

				return resp.StatusCode, body
			}

			for _, path := range tt.own {
				if status, body := get("kept", path); status != http.StatusNotFound {
					t.Errorf("%s of a local-only name = %d %s, want 404", path, status, body)
				}
			}

			if n := asked.Load(); n != 0 && !tt.asksForName {
				t.Errorf("the upstream got %d requests for local-only names", n)
			}

			for _, path := range tt.own {
				if status, body := get("open", path); status != http.StatusOK {
					t.Errorf("%s without the setting = %d %s, want 200", path, status, body)
				}

				if status, body := get("kept", path); status != http.StatusNotFound {
					t.Errorf("%s of a cached local-only name = %d %s, want 404", path, status, body)
				}
			}

			for _, path := range tt.others {
				if status, body := get("kept", path); status != http.StatusOK {
					t.Errorf("%s of another name = %d %s, want 200", path, status, body)
				}
			}

			for _, list := range tt.lists {
				checkLocalOnlyList(t, list, get)
			}

			if tt.format == "rpm" {
				for repo, want := range map[string][]string{
					"open": {
						"acme",
						"curl",
					},
					"kept": {
						"curl",
					},
				} {
					_, locations := primaryLocations(t, srv, "/artifactory/"+repo)

					names := make([]string, 0, len(locations))
					for name := range locations {
						names = append(names, name)
					}

					slices.Sort(names)

					if !slices.Equal(names, want) {
						t.Errorf("packages in the repodata of %s = %v, want %v", repo, names, want)
					}
				}
			}
		})
	}
}

func checkLocalOnlyList(t *testing.T, list localOnlyList, get func(repo, path string) (int, string)) {
	t.Helper()

	for _, repo := range []string{
		"open",
		"kept",
	} {
		status, body := get(repo, list.path)
		if status != http.StatusOK {
			t.Errorf("%s of %s = %d %s, want 200", list.path, repo, status, body)
			continue
		}

		if list.read != nil {
			body = list.read(t, body)
		}

		if !strings.Contains(body, list.others) {
			t.Errorf("%s of %s lacks %q:\n%s", list.path, repo, list.others, body)
		}

		if list.own != "" && strings.Contains(body, list.own) != (repo == "open") {
			t.Errorf("%s of %s, contains %q = %t:\n%s", list.path, repo, list.own, repo != "open", body)
		}
	}
}

func gunzippedText(t *testing.T, body string) string {
	t.Helper()

	zr, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}

	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}

	return string(plain)
}
