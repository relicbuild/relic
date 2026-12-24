//go:build integration

package integration

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"relic/api/adapters/artifactory/transfer"
)

type asAdmin struct{}

func (asAdmin) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth("admin", "password")

	return http.DefaultTransport.RoundTrip(r)
}

type relicAPIOnly struct{}

func (relicAPIOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/artifactory/") {
		return nil, fmt.Errorf("the import wrote %s %s through the compatibility adapter", r.Method, r.URL.Path)
	}

	return asAdmin{}.RoundTrip(r)
}

type firstLookupFails struct {
	repository string
	failed     atomic.Bool
}

func (f *firstLookupFails) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, ".RepositoryService/GetRepository") || r.Body == nil {
		return relicAPIOnly{}.RoundTrip(r)
	}

	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()

	if err != nil {
		return nil, err
	}

	if bytes.Contains(body, []byte(f.repository)) && f.failed.CompareAndSwap(false, true) {
		return nil, errors.New("connection reset")
	}

	r = r.Clone(r.Context())
	r.Body = io.NopCloser(bytes.NewReader(body))

	return relicAPIOnly{}.RoundTrip(r)
}

type jarPropertiesUnavailable struct{}

func (jarPropertiesUnavailable) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.RawQuery == "properties" && strings.HasSuffix(r.URL.Path, "/app-1.0.jar") {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       http.NoBody,
			Request:    r,
		}, nil
	}

	return asAdmin{}.RoundTrip(r)
}

func TestImportArtifactory(t *testing.T) {
	t.Parallel()

	src, dst := server(t), server(t)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/libs-local",
			body:   `{"rclass":"local","packageType":"maven","description":"libraries"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/npm-remote",
			body:   `{"rclass":"remote","packageType":"npm","url":"https://registry.npmjs.org"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/libs",
			body:   `{"rclass":"virtual","packageType":"maven","repositories":["libs-local"],"defaultDeploymentRepo":"libs-local"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/groups/devs",
			body:   `{"description":"developers"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/carol",
			body:   `{"email":"carol@example.com","password":"Carol-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/devs-libs",
			body: `{"name":"devs-libs","repo":{"repositories":["libs-local"],"include-patterns":["**"],` +
				`"actions":{"groups":{"devs":["read","write"]},"users":{"carol":["read"]}}}}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/libs-local/org/app/1.0/app-1.0.jar",
			body:   "jar bytes",
		},
		{
			method: "PUT",
			path:   "/artifactory/libs-local/org/app/1.0/app-1.0.pom",
			body:   "<project/>",
		},
		{
			method: "PUT",
			path:   "/artifactory/api/storage/libs-local/org/app/1.0/app-1.0.jar?properties=release=1.0;qa=passed,signed",
		},
	} {
		if resp, body := do(t, src, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	servers := func() (transfer.Server, transfer.Server) {
		source := transfer.Server{
			URL: src.URL,
			Client: &http.Client{
				Transport: asAdmin{},
			},
		}
		destination := transfer.Server{
			URL: dst.URL,
			Client: &http.Client{
				Transport: relicAPIOnly{},
			},
		}

		return source, destination
	}

	s, d := servers()

	report, err := transfer.Import(t.Context(), s, d, transfer.Options{
		DryRun: true,
	})
	if err != nil || report.Repositories.Created != 3 || report.Files.Copied != 2 || len(report.Errors) != 0 {
		t.Fatalf("dry run = %+v %v", report, err)
	}

	if resp, _ := do(t, dst, call{
		method: "GET",
		path:   "/artifactory/api/repositories/libs-local",
	}); resp.StatusCode != 400 {
		t.Errorf("the dry run created a repository: %d", resp.StatusCode)
	}

	report, err = transfer.Import(t.Context(), transfer.Server{
		URL: src.URL,
		Client: &http.Client{
			Transport: jarPropertiesUnavailable{},
		},
	}, d, transfer.Options{})
	if err != nil || len(report.Errors) == 0 || report.Groups.Created < 1 || report.Repositories.Created != 3 ||
		report.Permissions.Created != 1 || report.Files.Copied != 1 {
		t.Fatalf("import without the jar's properties = %+v %v, want the jar refused", report, err)
	}

	if !slices.ContainsFunc(report.Notes, func(n string) bool {
		return strings.Contains(n, "devs-libs") && strings.Contains(n, "carol")
	}) {
		t.Errorf("notes = %v; want one that says the grant to carol, who was not imported, is left out", report.Notes)
	}

	report, err = transfer.Import(t.Context(), s, d, transfer.Options{})
	if err != nil || len(report.Errors) != 0 || report.Files.Copied != 1 || report.Files.Skipped != 1 {
		t.Fatalf("import run again = %+v %v, want the jar copied", report, err)
	}

	copied := 2

	for path, want := range map[string]string{
		"/artifactory/api/repositories/libs":                                     `"defaultDeploymentRepo":"libs-local"`,
		"/artifactory/api/v2/security/permissions/devs-libs":                     `"devs"`,
		"/artifactory/libs-local/org/app/1.0/app-1.0.jar":                        "jar bytes",
		"/artifactory/api/storage/libs-local/org/app/1.0/app-1.0.jar?properties": "\"qa\": [\n      \"passed\",\n      \"signed\"\n    ]",
	} {
		resp, body := do(t, dst, call{
			method: "GET",
			path:   path,
		})
		if resp.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("GET %s = %d %q; want %q", path, resp.StatusCode, body, want)
		}
	}

	report, err = transfer.Import(t.Context(), s, d, transfer.Options{})
	if err != nil || report.Repositories.Created != 0 || report.Repositories.Skipped != 3 || report.Files.Copied != 0 ||
		report.Files.Skipped != copied {
		t.Errorf("second import = %+v %v", report, err)
	}

	report, err = transfer.Import(t.Context(), s, d, transfer.Options{
		Repositories: []string{
			"npm-remote",
		},
		Update: true,
	})
	if err != nil || report.Repositories.Updated != 1 || report.Files.Copied+report.Files.Skipped != 0 {
		t.Errorf("one repository = %+v %v", report, err)
	}
}

func TestImportArtifactoryNestedVirtualRepositories(t *testing.T) {
	t.Parallel()

	src := server(t)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/npm-local",
			body:   `{"rclass":"local","packageType":"npm"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/npm-group",
			body:   `{"rclass":"virtual","packageType":"npm","repositories":["npm-local"],"defaultDeploymentRepo":"npm-local"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/all-npm",
			body:   `{"rclass":"virtual","packageType":"npm","repositories":["npm-group"]}`,
		},
	} {
		if resp, body := do(t, src, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	source := transfer.Server{
		URL: src.URL,
		Client: &http.Client{
			Transport: asAdmin{},
		},
	}

	tests := []struct {
		name         string
		repositories []string
		wantCreated  int
		wantMembers  map[string]string
		wantNote     string
	}{
		{
			name:        "every repository",
			wantCreated: 3,
			wantMembers: map[string]string{
				"all-npm":   `"repositories":["npm-group"]`,
				"npm-group": `"repositories":["npm-local"]`,
			},
		},
		{
			name: "a virtual repository without its members",
			repositories: []string{
				"npm-local",
				"all-npm",
			},
			wantCreated: 2,
			wantMembers: map[string]string{
				"all-npm": `"repositories":[]`,
			},
			wantNote: "npm-group",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dst := server(t)

			report, err := transfer.Import(t.Context(), source, transfer.Server{
				URL: dst.URL,
				Client: &http.Client{
					Transport: relicAPIOnly{},
				},
			}, transfer.Options{
				Repositories: tt.repositories,
			})
			if err != nil || len(report.Errors) != 0 || report.Repositories.Created != tt.wantCreated {
				t.Fatalf("import = %+v %v; want %d repositories created", report, err, tt.wantCreated)
			}

			for key, want := range tt.wantMembers {
				resp, body := do(t, dst, call{
					method: "GET",
					path:   "/artifactory/api/repositories/" + key,
				})
				if resp.StatusCode != 200 || !strings.Contains(body, want) {
					t.Errorf("GET %s = %d %s; want %s", key, resp.StatusCode, body, want)
				}
			}

			if tt.wantNote != "" && !slices.ContainsFunc(report.Notes, func(n string) bool {
				return strings.Contains(n, tt.wantNote)
			}) {
				t.Errorf("notes = %v; want one that names %s", report.Notes, tt.wantNote)
			}
		})
	}

	t.Run("a member lookup that fails leaves the virtual repository as it was", func(t *testing.T) {
		t.Parallel()

		dst := server(t)
		if report, err := transfer.Import(t.Context(), source, transfer.Server{
			URL: dst.URL,
			Client: &http.Client{
				Transport: relicAPIOnly{},
			},
		}, transfer.Options{}); err != nil || len(report.Errors) != 0 {
			t.Fatalf("first import = %+v %v", report, err)
		}

		lookups := &firstLookupFails{
			repository: "npm-group",
		}

		report, err := transfer.Import(t.Context(), source, transfer.Server{
			URL: dst.URL,
			Client: &http.Client{
				Transport: lookups,
			},
		}, transfer.Options{
			Repositories: []string{
				"all-npm",
			},
			Update: true,
		})
		if err != nil || !lookups.failed.Load() {
			t.Fatalf("import = %+v %v, lookup failed %v; want one failed lookup", report, err, lookups.failed.Load())
		}

		if report.Repositories.Updated != 0 || !slices.ContainsFunc(report.Errors, func(e string) bool {
			return strings.Contains(e, "all-npm") && strings.Contains(e, "npm-group")
		}) {
			t.Errorf("report = %+v; want all-npm not updated and an error that names npm-group", report)
		}

		resp, body := do(t, dst, call{
			method: "GET",
			path:   "/artifactory/api/repositories/all-npm",
		})
		if resp.StatusCode != 200 || !strings.Contains(body, `"repositories":["npm-group"]`) {
			t.Errorf("GET all-npm = %d %s; want it to keep npm-group", resp.StatusCode, body)
		}
	})
}

func TestImportArtifactoryLeavesOutProjectsRelicDoesNotHave(t *testing.T) {
	t.Parallel()

	src, dst := server(t), server(t)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/api/v1/projects/acme",
			body:   `{"key":"acme"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/acme-libs",
			body:   `{"rclass":"local","packageType":"generic","projectKey":"acme"}`,
		},
	} {
		if resp, body := do(t, src, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	report, err := transfer.Import(t.Context(), transfer.Server{
		URL: src.URL,
		Client: &http.Client{
			Transport: asAdmin{},
		},
	}, transfer.Server{
		URL: dst.URL,
		Client: &http.Client{
			Transport: relicAPIOnly{},
		},
	}, transfer.Options{})
	if err != nil || len(report.Errors) != 0 || report.Repositories.Created != 1 {
		t.Fatalf("import = %+v %v; want acme-libs created", report, err)
	}

	if !slices.ContainsFunc(report.Notes, func(n string) bool {
		return strings.Contains(n, "acme-libs") && strings.Contains(n, "project acme")
	}) {
		t.Errorf("notes = %v; want one that says acme-libs is copied without project acme", report.Notes)
	}

	resp, body := do(t, dst, call{
		method: "GET",
		path:   "/api/v1/repositories/acme-libs",
	})
	if resp.StatusCode != 200 || strings.Contains(body, `"project":"acme"`) {
		t.Errorf("GET acme-libs = %d %s; want it without a project", resp.StatusCode, body)
	}
}
