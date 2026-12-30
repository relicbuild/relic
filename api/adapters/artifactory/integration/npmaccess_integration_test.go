//go:build integration

package integration

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNpmTarballNeedsReadAccess(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tarball")
	}))
	t.Cleanup(upstream.Close)

	srv := server(t)

	createChecksumRepository(t, srv, "own", `{"rclass":"local","packageType":"npm"}`)
	createChecksumRepository(t, srv, "upstream", fmt.Sprintf(
		`{"rclass":"remote","packageType":"npm","url":%q}`, upstream.URL,
	))

	tarball := base64.StdEncoding.EncodeToString(npmTarball(t, "open", "1.0.0"))

	requests := []call{
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/readers",
			body: `{"name":"readers","repo":{"repositories":["own","upstream"],"include-patterns":["**"],` +
				`"exclude-patterns":["secret/**"],"actions":{"users":{"reader":["read"]}}}}`,
		},
	}
	for _, user := range []string{
		"stranger",
		"reader",
	} {
		requests = append([]call{
			{
				method: "PUT",
				path:   "/artifactory/api/security/users/" + user,
				body:   fmt.Sprintf(`{"email":"%s@example.com","password":"Reader-pass-1"}`, user),
			},
		}, requests...)
	}

	for _, name := range []string{
		"open",
		"secret",
	} {
		requests = append(requests, call{
			method: "PUT",
			path:   "/artifactory/api/npm/own/" + name,
			body: fmt.Sprintf(`{"name":%[1]q,"versions":{"1.0.0":{"name":%[1]q,"version":"1.0.0"}},`+
				`"_attachments":{"%[1]s-1.0.0.tgz":{"data":%[2]q}}}`, name, tarball),
		})
	}

	for _, c := range requests {
		if resp, body := do(t, srv, c); resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	for _, mount := range []string{
		"/npm/",
		"/artifactory/api/npm/",
	} {
		for _, repo := range []string{
			"own",
			"upstream",
		} {
			for _, name := range []string{
				"open",
				"secret",
			} {
				for _, user := range []string{
					"reader",
					"stranger",
				} {
					path := fmt.Sprintf("%s%s/%s/-/%s-1.0.0.tgz", mount, repo, name, name)
					resp, body := do(t, srv, call{
						method:  "GET",
						path:    path,
						headers: basicAuthHeader(user, "Reader-pass-1"),
					})

					allowed := user == "reader" && name == "open"
					if (resp.StatusCode == http.StatusOK) != allowed || resp.StatusCode >= 500 {
						t.Errorf("%s: GET %s = %d %s, want it allowed: %t", user, path, resp.StatusCode, body, allowed)
					}

					if allowed {
						continue
					}

					var refusal struct {
						Error string `json:"error"`
					}

					if err := json.Unmarshal([]byte(body), &refusal); err != nil || refusal.Error == "" {
						t.Errorf("%s: GET %s = %s, want the reason in the field npm prints", user, path, body)
					}
				}
			}
		}
	}
}
