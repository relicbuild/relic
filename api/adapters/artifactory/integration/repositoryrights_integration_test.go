//go:build integration

package integration

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	relicv1 "relic/api/gen/relic/v1"
	"relic/api/gen/relic/v1/relicv1connect"
)

func TestGetRepositoryTellsTheCallerWhetherTheyMayUploadAndDelete(t *testing.T) {
	t.Parallel()

	srv := server(t)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/rights-local",
			body:   `{"rclass":"local","packageType":"generic"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/rights-virtual",
			body: `{"rclass":"virtual","packageType":"generic","repositories":["rights-local"],` +
				`"defaultDeploymentRepo":"rights-local"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/repositories/rights-remote",
			body:   `{"rclass":"remote","packageType":"generic","url":"https://example.com/files"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/reader",
			body:   `{"email":"reader@example.com","password":"Reader-pass-123"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/writer",
			body:   `{"email":"writer@example.com","password":"Writer-pass-123"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/rights-read",
			body: `{"name":"rights-read","repo":{"repositories":["rights-local","rights-virtual","rights-remote"],` +
				`"actions":{"users":{"reader":["read"],"writer":["read"]}}}}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/rights-write",
			body: `{"name":"rights-write","repo":{"repositories":["rights-local"],` +
				`"actions":{"users":{"writer":["read","write","delete"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	tests := []struct {
		name       string
		user       string
		password   string
		repository string
		canUpload  bool
		canDelete  bool
	}{
		{
			name:       "reader on a local repository",
			user:       "reader",
			password:   "Reader-pass-123",
			repository: "rights-local",
		},
		{
			name:       "reader on a virtual repository",
			user:       "reader",
			password:   "Reader-pass-123",
			repository: "rights-virtual",
		},
		{
			name:       "reader on a remote repository",
			user:       "reader",
			password:   "Reader-pass-123",
			repository: "rights-remote",
		},
		{
			name:       "writer on a local repository",
			user:       "writer",
			password:   "Writer-pass-123",
			repository: "rights-local",
			canUpload:  true,
			canDelete:  true,
		},
		{
			name:       "writer on a virtual repository deploying to a local they may write",
			user:       "writer",
			password:   "Writer-pass-123",
			repository: "rights-virtual",
			canUpload:  true,
		},
		{
			name:       "writer on a remote repository they may only read",
			user:       "writer",
			password:   "Writer-pass-123",
			repository: "rights-remote",
		},
		{
			name:       "administrator on a local repository",
			user:       "admin",
			password:   "password",
			repository: "rights-local",
			canUpload:  true,
			canDelete:  true,
		},
		{
			name:       "administrator on a virtual repository",
			user:       "admin",
			password:   "password",
			repository: "rights-virtual",
			canUpload:  true,
		},
		{
			name:       "administrator on a remote repository",
			user:       "admin",
			password:   "password",
			repository: "rights-remote",
			canDelete:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			repos := relicv1connect.NewRepositoryServiceClient(apiClient(relicHTTP(tt.user, tt.password), srv.URL))

			resp, err := repos.GetRepository(t.Context(), &relicv1.GetRepositoryRequest{
				Name: tt.repository,
			})
			if err != nil {
				t.Fatal(err)
			}

			if got := resp.GetCanUpload(); got != tt.canUpload {
				t.Errorf("can_upload = %v, want %v", got, tt.canUpload)
			}

			if got := resp.GetCanDelete(); got != tt.canDelete {
				t.Errorf("can_delete = %v, want %v", got, tt.canDelete)
			}
		})
	}
}

func TestARepositoryTheCallerMayNotUseAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()

	requests := []struct {
		packageType, method, path, body string
	}{
		{
			packageType: "npm",
			method:      "GET",
			path:        "/npm/{repo}/-/v1/search?text=x",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/artifactory/api/npm/{repo}/-/v1/search?text=x",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/npm/{repo}/-/ping",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/artifactory/api/npm/{repo}/-/ping",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/npm/{repo}/-/npm/v1/keys",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/artifactory/api/npm/{repo}/-/npm/v1/keys",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/npm/{repo}/lodash",
		},
		{
			packageType: "npm",
			method:      "GET",
			path:        "/artifactory/api/npm/{repo}/lodash",
		},
		{
			packageType: "npm",
			method:      "PUT",
			path:        "/npm/{repo}/lodash",
			body:        "{}",
		},
		{
			packageType: "npm",
			method:      "PUT",
			path:        "/artifactory/api/npm/{repo}/lodash",
			body:        "{}",
		},
		{
			packageType: "npm",
			method:      "POST",
			path:        "/npm/{repo}/-/npm/v1/security/audits",
			body:        "{}",
		},
		{
			packageType: "npm",
			method:      "POST",
			path:        "/artifactory/api/npm/{repo}/-/npm/v1/security/audits",
			body:        "{}",
		},
		{
			packageType: "pypi",
			method:      "GET",
			path:        "/pypi/{repo}/simple/",
		},
		{
			packageType: "pypi",
			method:      "GET",
			path:        "/artifactory/api/pypi/{repo}/simple/",
		},
		{
			packageType: "pypi",
			method:      "POST",
			path:        "/pypi/{repo}/",
			body:        "x",
		},
		{
			packageType: "pypi",
			method:      "POST",
			path:        "/artifactory/api/pypi/{repo}/",
			body:        "x",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/nuget/v3/{repo}/index.json",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/artifactory/api/nuget/v3/{repo}/index.json",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/nuget/v3/{repo}/query",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/artifactory/api/nuget/v3/{repo}/query",
		},
		{
			packageType: "nuget",
			method:      "PUT",
			path:        "/nuget/v3/{repo}/package",
			body:        "x",
		},
		{
			packageType: "nuget",
			method:      "PUT",
			path:        "/artifactory/api/nuget/v3/{repo}/package",
			body:        "x",
		},
		{
			packageType: "nuget",
			method:      "DELETE",
			path:        "/nuget/v3/{repo}/Demo/1.0.0",
		},
		{
			packageType: "nuget",
			method:      "DELETE",
			path:        "/artifactory/api/nuget/v3/{repo}/Demo/1.0.0",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/nuget/{repo}/$metadata",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/artifactory/api/nuget/{repo}/$metadata",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/nuget/{repo}/Search()",
		},
		{
			packageType: "nuget",
			method:      "GET",
			path:        "/artifactory/api/nuget/{repo}/Search()",
		},
		{
			packageType: "gems",
			method:      "GET",
			path:        "/gems/{repo}/versions",
		},
		{
			packageType: "gems",
			method:      "GET",
			path:        "/artifactory/api/gems/{repo}/versions",
		},
		{
			packageType: "gems",
			method:      "GET",
			path:        "/gems/{repo}/api/v1/api_key",
		},
		{
			packageType: "gems",
			method:      "GET",
			path:        "/artifactory/api/gems/{repo}/api/v1/api_key",
		},
		{
			packageType: "gems",
			method:      "POST",
			path:        "/gems/{repo}/api/v1/gems",
			body:        "x",
		},
		{
			packageType: "gems",
			method:      "POST",
			path:        "/artifactory/api/gems/{repo}/api/v1/gems",
			body:        "x",
		},
		{
			packageType: "cargo",
			method:      "GET",
			path:        "/cargo/{repo}/index/config.json",
		},
		{
			packageType: "cargo",
			method:      "GET",
			path:        "/artifactory/api/cargo/{repo}/index/config.json",
		},
		{
			packageType: "cargo",
			method:      "PUT",
			path:        "/cargo/{repo}/api/v1/crates/new",
			body:        "x",
		},
		{
			packageType: "cargo",
			method:      "PUT",
			path:        "/artifactory/api/cargo/{repo}/api/v1/crates/new",
			body:        "x",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/conan/{repo}/v2/ping",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/artifactory/api/conan/{repo}/v2/ping",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/conan/{repo}/v2/users/check_credentials",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/artifactory/api/conan/{repo}/v2/users/check_credentials",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/conan/{repo}/v2/conans/search?q=x",
		},
		{
			packageType: "conan",
			method:      "GET",
			path:        "/artifactory/api/conan/{repo}/v2/conans/search?q=x",
		},
		{
			packageType: "huggingfaceml",
			method:      "GET",
			path:        "/huggingface/{repo}/api/whoami-v2",
		},
		{
			packageType: "huggingfaceml",
			method:      "GET",
			path:        "/artifactory/api/huggingfaceml/{repo}/api/whoami-v2",
		},
		{
			packageType: "huggingfaceml",
			method:      "GET",
			path:        "/huggingface/{repo}/api/models/acme/bert",
		},
		{
			packageType: "huggingfaceml",
			method:      "GET",
			path:        "/artifactory/api/huggingfaceml/{repo}/api/models/acme/bert",
		},
		{
			packageType: "huggingfaceml",
			method:      "POST",
			path:        "/huggingface/{repo}/api/repos/create",
			body:        "{}",
		},
		{
			packageType: "huggingfaceml",
			method:      "POST",
			path:        "/artifactory/api/huggingfaceml/{repo}/api/repos/create",
			body:        "{}",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/go/{repo}/x.org/y/@v/list",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/artifactory/api/go/{repo}/x.org/y/@v/list",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/go/{repo}/x.org/y/@v/main.info",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/artifactory/api/go/{repo}/x.org/y/@v/main.info",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/go/{repo}/sumdb/sum.golang.org/supported",
		},
		{
			packageType: "go",
			method:      "GET",
			path:        "/artifactory/api/go/{repo}/sumdb/sum.golang.org/supported",
		},
		{
			packageType: "go",
			method:      "PUT",
			path:        "/go/{repo}/x.org/y/@v/v1.0.0.mod",
			body:        "x",
		},
		{
			packageType: "go",
			method:      "PUT",
			path:        "/artifactory/api/go/{repo}/x.org/y/@v/v1.0.0.mod",
			body:        "x",
		},
		{
			packageType: "terraform",
			method:      "GET",
			path:        "/terraform/{repo}/providers/registry.terraform.io/hashicorp/aws/index.json",
		},
		{
			packageType: "terraform",
			method:      "GET",
			path:        "/artifactory/api/terraform/{repo}/providers/registry.terraform.io/hashicorp/aws/index.json",
		},
		{
			packageType: "nix",
			method:      "GET",
			path:        "/nix/{repo}/nix-cache-info",
		},
		{
			packageType: "nix",
			method:      "GET",
			path:        "/artifactory/api/nix/{repo}/nix-cache-info",
		},
		{
			packageType: "nix",
			method:      "PUT",
			path:        "/nix/{repo}/nix-cache-info",
			body:        "x",
		},
		{
			packageType: "nix",
			method:      "PUT",
			path:        "/artifactory/api/nix/{repo}/nix-cache-info",
			body:        "x",
		},
		{
			packageType: "helm",
			method:      "GET",
			path:        "/helm/{repo}/index.yaml",
		},
		{
			packageType: "helm",
			method:      "GET",
			path:        "/artifactory/api/helm/{repo}/index.yaml",
		},
		{
			packageType: "helm",
			method:      "PUT",
			path:        "/helm/{repo}/demo-1.0.0.tgz",
			body:        "x",
		},
		{
			packageType: "helm",
			method:      "PUT",
			path:        "/artifactory/api/helm/{repo}/demo-1.0.0.tgz",
			body:        "x",
		},
		{
			packageType: "maven",
			method:      "GET",
			path:        "/maven/{repo}/a/b.txt",
		},
		{
			packageType: "maven",
			method:      "PUT",
			path:        "/maven/{repo}/a/b.txt",
			body:        "x",
		},
		{
			packageType: "gradle",
			method:      "GET",
			path:        "/gradle/{repo}/a/b.txt",
		},
		{
			packageType: "gradle",
			method:      "PUT",
			path:        "/gradle/{repo}/a/b.txt",
			body:        "x",
		},
		{
			packageType: "debian",
			method:      "GET",
			path:        "/debian/{repo}/dists/stable/Release",
		},
		{
			packageType: "debian",
			method:      "PUT",
			path:        "/debian/{repo}/a.txt",
			body:        "x",
		},
		{
			packageType: "rpm",
			method:      "GET",
			path:        "/rpm/{repo}/repodata/repomd.xml",
		},
		{
			packageType: "rpm",
			method:      "PUT",
			path:        "/rpm/{repo}/a.txt",
			body:        "x",
		},
		{
			packageType: "alpine",
			method:      "GET",
			path:        "/alpine/{repo}/v3.21/main/x86_64/APKINDEX.tar.gz",
		},
		{
			packageType: "alpine",
			method:      "PUT",
			path:        "/alpine/{repo}/a.txt",
			body:        "x",
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/lfs/{repo}/objects/batch",
			body:        `{"operation":"download","objects":[]}`,
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/artifactory/api/lfs/{repo}/objects/batch",
			body:        `{"operation":"download","objects":[]}`,
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/lfs/{repo}/objects/batch",
			body:        `{"operation":"upload","objects":[]}`,
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/artifactory/api/lfs/{repo}/objects/batch",
			body:        `{"operation":"upload","objects":[]}`,
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/lfs/{repo}/locks/verify",
			body:        "{}",
		},
		{
			packageType: "gitlfs",
			method:      "POST",
			path:        "/artifactory/api/lfs/{repo}/locks/verify",
			body:        "{}",
		},
		{
			packageType: "gitlfs",
			method:      "GET",
			path:        "/lfs/{repo}/locks",
		},
		{
			packageType: "gitlfs",
			method:      "GET",
			path:        "/artifactory/api/lfs/{repo}/locks",
		},
		{
			packageType: "docker",
			method:      "GET",
			path:        "/v2/{repo}/app/manifests/latest",
		},
		{
			packageType: "docker",
			method:      "GET",
			path:        "/v2/{repo}/app/tags/list",
		},
		{
			packageType: "docker",
			method:      "POST",
			path:        "/v2/{repo}/app/blobs/uploads/",
		},
		{
			packageType: "generic",
			method:      "GET",
			path:        "/api/v1/files/{repo}/a.txt",
		},
		{
			packageType: "generic",
			method:      "PUT",
			path:        "/api/v1/files/{repo}/a.txt",
			body:        "x",
		},
		{
			packageType: "generic",
			method:      "GET",
			path:        "/artifactory/{repo}/a.txt",
		},
		{
			packageType: "generic",
			method:      "PUT",
			path:        "/artifactory/{repo}/a.txt",
			body:        "x",
		},
		{
			packageType: "generic",
			method:      "DELETE",
			path:        "/artifactory/{repo}/a.txt",
		},
		{
			packageType: "terraform",
			method:      "GET",
			path:        "/terraform/v1/modules/{repo}__acme/network/aws/versions",
		},
		{
			packageType: "terraform",
			method:      "GET",
			path:        "/artifactory/api/terraform/v1/modules/{repo}__acme/network/aws/versions",
		},
		{
			packageType: "docker",
			method:      "GET",
			path:        "/artifactory/api/docker/{repo}/v2/app/tags/list",
		},
	}

	srv := server(t)
	created := map[string]bool{}

	for _, tt := range requests {
		if created[tt.packageType] {
			continue
		}

		created[tt.packageType] = true
		createChecksumRepository(
			t,
			srv,
			"hidden-"+tt.packageType,
			`{"rclass":"local","packageType":"`+tt.packageType+`"}`,
		)
		createChecksumRepository(
			t,
			srv,
			"joined-"+tt.packageType,
			`{"rclass":"virtual","packageType":"`+tt.packageType+`","repositories":["hidden-`+tt.packageType+`"]}`,
		)
	}

	if resp, body := do(t, srv, call{
		method: "PUT",
		path:   "/artifactory/api/security/users/outsider",
		body:   `{"email":"outsider@example.com","password":"Outsider-pass-1"}`,
	}); resp.StatusCode/100 != 2 {
		t.Fatalf("create the outsider = %d %s", resp.StatusCode, body)
	}

	for _, tt := range requests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			t.Parallel()

			for _, user := range []string{
				"",
				"outsider",
			} {
				ask := func(repo string) (reply, string) {
					return answerFor(
						t,
						srv,
						user,
						tt.method,
						strings.ReplaceAll(tt.path, "{repo}", repo),
						repo,
						tt.body,
					)
				}

				missing, missingBody := ask("missing-" + tt.packageType)

				wantStatus := http.StatusNotFound
				if user == "" {
					wantStatus = http.StatusUnauthorized
				}

				if missing.StatusCode != wantStatus {
					t.Errorf(
						"a missing repository answers %q %d %s, want %d",
						user,
						missing.StatusCode,
						missingBody,
						wantStatus,
					)
				}

				if user == "" && !strings.HasPrefix(tt.path, "/api/v1/") &&
					missing.Header.Get("Www-Authenticate") == "" {
					t.Error("an anonymous request gets no challenge")
				}

				for _, repo := range []string{
					"hidden-" + tt.packageType,
					"joined-" + tt.packageType,
				} {
					got, body := ask(repo)
					if got.StatusCode != missing.StatusCode || body != missingBody ||
						!reflect.DeepEqual(got.Header, missing.Header) {
						t.Errorf(
							"%s answers %q %d %v %s, a missing repository %d %v %s",
							repo,
							user,
							got.StatusCode,
							got.Header,
							body,
							missing.StatusCode,
							missing.Header,
							missingBody,
						)
					}
				}
			}
		})
	}
}

func answerFor(t *testing.T, srv *httptest.Server, user, method, path, repo, body string) (reply, string) {
	t.Helper()

	c := call{
		method: method,
		path:   path,
		body:   body,
		noAuth: true,
		headers: map[string]string{
			"Content-Type": "application/json",
		},
	}
	if user != "" {
		c.headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":Outsider-pass-1"))
	}

	resp, answer := do(t, srv, c)

	for _, name := range []string{
		"Date",
		"Content-Length",
		"X-Request-Id",
	} {
		resp.Header.Del(name)
	}

	for _, values := range resp.Header {
		for i := range values {
			values[i] = strings.ReplaceAll(values[i], repo, "{repo}")
		}
	}

	return resp, strings.ReplaceAll(answer, repo, "{repo}")
}

func TestAHiddenVirtualRepositoryTakesUploadsForAUsableOne(t *testing.T) {
	t.Parallel()

	srv := server(t)
	createChecksumRepository(t, srv, "usable-local", `{"rclass":"local","packageType":"maven"}`)
	createChecksumRepository(
		t,
		srv,
		"hidden-virtual",
		`{"rclass":"virtual","packageType":"maven","repositories":["usable-local"],"defaultDeploymentRepo":"usable-local"}`,
	)

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/deployer",
			body:   `{"email":"deployer@example.com","password":"Outsider-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/deployer",
			body: `{"name":"deployer","repo":{"repositories":["usable-local"],` +
				`"actions":{"users":{"deployer":["read","write"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	for _, tt := range []struct {
		method, path string
		want         int
	}{
		{
			method: "PUT",
			path:   "/maven/hidden-virtual/a/native.txt",
			want:   http.StatusCreated,
		},
		{
			method: "PUT",
			path:   "/artifactory/hidden-virtual/a/adapter.txt",
			want:   http.StatusCreated,
		},
		{
			method: "GET",
			path:   "/maven/hidden-virtual/a/native.txt",
			want:   http.StatusNotFound,
		},
		{
			method: "GET",
			path:   "/maven/usable-local/a/native.txt",
			want:   http.StatusOK,
		},
	} {
		if resp, body := answerFor(
			t,
			srv,
			"deployer",
			tt.method,
			tt.path,
			"hidden-virtual",
			"x",
		); resp.StatusCode != tt.want {
			t.Errorf("%s %s = %d %s, want %d", tt.method, tt.path, resp.StatusCode, body, tt.want)
		}
	}
}
