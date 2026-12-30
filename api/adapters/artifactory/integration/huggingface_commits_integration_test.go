//go:build integration

package integration

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func hubCommit(t *testing.T, srv *httptest.Server, model string, operations ...string) (reply, string) {
	t.Helper()

	return do(t, srv, call{
		method: "POST",
		path:   "/huggingface/" + model + "/commit/main",
		body:   strings.Join(operations, "\n"),
	})
}

func hubCommitID(t *testing.T, srv *httptest.Server, model string, operations ...string) string {
	t.Helper()

	resp, body := hubCommit(t, srv, model, operations...)

	var commit struct {
		CommitOid string `json:"commitOid"`
	}
	if err := json.Unmarshal([]byte(body), &commit); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("commit to %s = %d %s", model, resp.StatusCode, body)
	}

	return commit.CommitOid
}

func hubFile(path, content string) string {
	return `{"key":"file","value":{"content":"` + base64.StdEncoding.EncodeToString([]byte(content)) +
		`","path":"` + path + `","encoding":"base64"}}`
}

func hubHeader(parent string) string {
	return `{"key":"header","value":{"summary":"upload","description":"","parentCommit":"` + parent + `"}}`
}

func TestHuggingFaceCommitChecksItsParent(t *testing.T) {
	t.Parallel()

	srv := server(t)
	createChecksumRepository(t, srv, "hf", `{"rclass":"local","packageType":"huggingfaceml"}`)

	const model = "hf/api/models/org/demo"

	first := hubCommitID(t, srv, model, hubFile("a.txt", "one"))
	second := hubCommitID(t, srv, model, hubHeader(first), hubFile("a.txt", "two"))

	for _, tt := range []struct {
		name, model, parent string
		want                int
	}{
		{
			name:   "an outdated parent",
			model:  model,
			parent: first,
			want:   http.StatusPreconditionFailed,
		},
		{
			name:   "an unknown parent",
			model:  model,
			parent: strings.Repeat("0", 40),
			want:   http.StatusPreconditionFailed,
		},
		{
			name:   "a parent in a new model",
			model:  "hf/api/models/org/new",
			parent: first,
			want:   http.StatusPreconditionFailed,
		},
		{
			name:   "a parent that is no commit id",
			model:  model,
			parent: "main",
			want:   http.StatusBadRequest,
		},
	} {
		resp, body := hubCommit(t, srv, tt.model, hubHeader(tt.parent), hubFile("a.txt", "three"))
		if resp.StatusCode != tt.want {
			t.Errorf("%s = %d %s, want %d", tt.name, resp.StatusCode, body, tt.want)
		}

		if tt.want == http.StatusPreconditionFailed && !strings.Contains(body, "Please refresh and try again.") {
			t.Errorf("%s = %s, want the hub's message", tt.name, body)
		}
	}

	if _, body := do(t, srv, call{
		method: "GET",
		path:   "/huggingface/hf/org/demo/resolve/main/a.txt",
	}); body != "two" {
		t.Errorf("a.txt after the refused commits = %q, want two", body)
	}

	hubCommitID(t, srv, model, hubHeader(strings.ToUpper(second[:7])), hubFile("a.txt", "three"))
	hubCommitID(t, srv, model, hubHeader(""), hubFile("a.txt", "four"))
}

func TestHuggingFaceCommitDeletesAFolder(t *testing.T) {
	t.Parallel()

	srv := server(t)
	createChecksumRepository(t, srv, "hf", `{"rclass":"local","packageType":"huggingfaceml"}`)

	for _, tt := range []struct {
		name, model, path string
		want              int
		left              []string
	}{
		{
			name:  "a folder",
			model: "org/plain",
			path:  "sub",
			want:  http.StatusOK,
			left: []string{
				"file config.json",
				"file subway.txt",
			},
		},
		{
			name:  "a folder named with a slash at its end",
			model: "org/slash",
			path:  "sub/deep/",
			want:  http.StatusOK,
			left: []string{
				"directory sub",
				"file config.json",
				"file sub/a.txt",
				"file subway.txt",
			},
		},
		{
			name:  "a missing folder",
			model: "org/missing",
			path:  "none",
			want:  http.StatusOK,
			left: []string{
				"directory sub",
				"directory sub/deep",
				"file config.json",
				"file sub/a.txt",
				"file sub/deep/b.txt",
				"file subway.txt",
			},
		},
		{
			name:  "a file",
			model: "org/file",
			path:  "config.json",
			want:  http.StatusBadRequest,
		},
		{
			name:  "the whole model",
			model: "org/root",
			path:  "/",
			want:  http.StatusBadRequest,
		},
		{
			name:  "a path out of the model",
			model: "org/outside",
			path:  "../../plain",
			want:  http.StatusBadRequest,
		},
	} {
		model := "hf/api/models/" + tt.model
		before := hubCommitID(
			t,
			srv,
			model,
			hubFile("config.json", "{}"),
			hubFile("sub/a.txt", "a"),
			hubFile("sub/deep/b.txt", "b"),
			hubFile("subway.txt", "s"),
		)

		resp, body := hubCommit(t, srv, model, `{"key":"deletedFolder","value":{"path":"`+tt.path+`"}}`)
		if resp.StatusCode != tt.want {
			t.Errorf("delete of %s = %d %s, want %d", tt.name, resp.StatusCode, body, tt.want)
		}

		if _, content := do(t, srv, call{
			method: "GET",
			path:   "/huggingface/hf/" + tt.model + "/resolve/" + before + "/sub/a.txt",
		}); content != "a" {
			t.Errorf("sub/a.txt of the commit before the delete of %s = %q, want a", tt.name, content)
		}

		if tt.left == nil {
			continue
		}

		_, tree := do(t, srv, call{
			method: "GET",
			path:   "/huggingface/" + model + "/tree/main?recursive=true",
		})
		if got := strings.Join(treeListing(t, tree), ", "); got != strings.Join(tt.left, ", ") {
			t.Errorf("tree after the delete of %s = %s, want %s", tt.name, got, strings.Join(tt.left, ", "))
		}
	}
}

func TestHuggingFaceVirtualSaysWhatIsMissing(t *testing.T) {
	t.Parallel()

	const upstreamSHA = "0123456789abcdef0123456789abcdef01234567"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/up/revision/main", "/api/models/org/up/revision/" + upstreamSHA:
			_, _ = w.Write([]byte(`{"id":"org/up","sha":"` + upstreamSHA + `","siblings":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)

	srv := server(t)

	for _, repo := range []struct {
		name, config string
	}{
		{
			name:   "hf-local",
			config: `{"rclass":"local","packageType":"huggingfaceml"}`,
		},
		{
			name:   "hf-remote",
			config: `{"rclass":"remote","packageType":"huggingfaceml","url":"` + upstream.URL + `"}`,
		},
		{
			name:   "hf-broken",
			config: `{"rclass":"remote","packageType":"huggingfaceml","url":"` + broken.URL + `"}`,
		},
		{
			name:   "hf",
			config: `{"rclass":"virtual","packageType":"huggingfaceml","repositories":["hf-local","hf-remote"]}`,
		},
		{
			name:   "hf-with-broken",
			config: `{"rclass":"virtual","packageType":"huggingfaceml","repositories":["hf-local","hf-broken"]}`,
		},
	} {
		createChecksumRepository(t, srv, repo.name, repo.config)
	}

	hubCommitID(t, srv, "hf-local/api/models/org/demo", hubFile("a.txt", "a"))

	for _, tt := range []struct {
		name, method, path string
		status             int
		code               string
	}{
		{
			name:   "a file of a local model",
			method: "HEAD",
			path:   "hf/org/demo/resolve/main/none.txt",
			status: http.StatusNotFound,
			code:   "EntryNotFound",
		},
		{
			name:   "a file of a remote model",
			method: "HEAD",
			path:   "hf/org/up/resolve/main/none.txt",
			status: http.StatusNotFound,
			code:   "EntryNotFound",
		},
		{
			name:   "a file of a commit of a remote model",
			method: "HEAD",
			path:   "hf/org/up/resolve/" + upstreamSHA + "/none.txt",
			status: http.StatusNotFound,
			code:   "EntryNotFound",
		},
		{
			name:   "a revision of a local model",
			method: "HEAD",
			path:   "hf/org/demo/resolve/v9/a.txt",
			status: http.StatusNotFound,
			code:   "RevisionNotFound",
		},
		{
			name:   "a commit of a local model",
			method: "HEAD",
			path:   "hf/org/demo/resolve/" + strings.Repeat("0", 40) + "/a.txt",
			status: http.StatusNotFound,
			code:   "RevisionNotFound",
		},
		{
			name:   "a revision of a remote model",
			method: "HEAD",
			path:   "hf/org/up/resolve/v9/a.txt",
			status: http.StatusNotFound,
			code:   "RevisionNotFound",
		},
		{
			name:   "the listing of a missing revision",
			method: "GET",
			path:   "hf/api/models/org/demo/revision/v9",
			status: http.StatusNotFound,
			code:   "RevisionNotFound",
		},
		{
			name:   "the commits of a missing revision",
			method: "GET",
			path:   "hf/api/models/org/up/commits/v9",
			status: http.StatusNotFound,
			code:   "RevisionNotFound",
		},
		{
			name:   "a model",
			method: "HEAD",
			path:   "hf/org/none/resolve/main/a.txt",
			status: http.StatusNotFound,
			code:   "RepoNotFound",
		},
		{
			name:   "a commit of a missing model",
			method: "HEAD",
			path:   "hf/org/none/resolve/" + upstreamSHA + "/a.txt",
			status: http.StatusNotFound,
			code:   "RepoNotFound",
		},
		{
			name:   "a file of a local model while the remote is down",
			method: "HEAD",
			path:   "hf-with-broken/org/demo/resolve/main/none.txt",
			status: http.StatusNotFound,
			code:   "EntryNotFound",
		},
		{
			name:   "a model while the remote is down",
			method: "HEAD",
			path:   "hf-with-broken/org/none/resolve/main/a.txt",
			status: http.StatusBadGateway,
		},
	} {
		resp, body := do(t, srv, call{
			method: tt.method,
			path:   "/huggingface/" + tt.path,
		})
		if code := resp.Header.Get("X-Error-Code"); resp.StatusCode != tt.status || code != tt.code {
			t.Errorf("%s = %d %q %s, want %d %q", tt.name, resp.StatusCode, code, body, tt.status, tt.code)
		}
	}
}

func TestHuggingFaceRefusalsNameTheRepository(t *testing.T) {
	t.Parallel()

	srv := server(t)
	createChecksumRepository(t, srv, "hf", `{"rclass":"local","packageType":"huggingfaceml"}`)
	hubCommitID(t, srv, "hf/api/models/team/bert", hubFile("config.json", "{}"))
	hubCommitID(t, srv, "hf/api/models/open/bert", hubFile("config.json", "{}"))

	for _, c := range []call{
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/outsider",
			body:   `{"email":"outsider@example.com","password":"Outsider-pass-1"}`,
		},
		{
			method: "PUT",
			path:   "/artifactory/api/security/users/reader",
			body:   `{"email":"reader@example.com","password":"Reader-pass-1"}`,
		},
		{
			method: "POST",
			path:   "/artifactory/api/v2/security/permissions/hf-open",
			body: `{"name":"hf-open","repo":{"repositories":["hf"],"include-patterns":["models/open/**"],` +
				`"actions":{"users":{"reader":["read"]}}}}`,
		},
	} {
		if resp, body := do(t, srv, c); resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}

	outsider := basicAuthHeader("outsider", "Outsider-pass-1")
	reader := basicAuthHeader("reader", "Reader-pass-1")

	for _, tt := range []struct {
		name, method, path string
		user               map[string]string
		status             int
		code               string
	}{
		{
			name:   "a file of a repository without access",
			method: "HEAD",
			path:   "hf/team/bert/resolve/main/config.json",
			user:   outsider,
			status: http.StatusNotFound,
			code:   "RepoNotFound",
		},
		{
			name:   "the listing of a repository without access",
			method: "GET",
			path:   "hf/api/models/team/bert/revision/main",
			user:   outsider,
			status: http.StatusNotFound,
			code:   "RepoNotFound",
		},
		{
			name:   "a commit to a repository without access",
			method: "POST",
			path:   "hf/api/models/team/bert/commit/main",
			user:   outsider,
			status: http.StatusNotFound,
			code:   "RepoNotFound",
		},
		{
			name:   "a model the reader may not read",
			method: "HEAD",
			path:   "hf/team/bert/resolve/main/config.json",
			user:   reader,
			status: http.StatusForbidden,
			code:   "RepoNotFound",
		},
		{
			name:   "a commit of a reader",
			method: "POST",
			path:   "hf/api/models/open/bert/commit/main",
			user:   reader,
			status: http.StatusForbidden,
		},
		{
			name:   "a file the reader may read",
			method: "HEAD",
			path:   "hf/open/bert/resolve/main/config.json",
			user:   reader,
			status: http.StatusOK,
		},
	} {
		resp, body := do(t, srv, call{
			method:  tt.method,
			path:    "/huggingface/" + tt.path,
			noAuth:  true,
			headers: tt.user,
		})
		if code := resp.Header.Get("X-Error-Code"); resp.StatusCode != tt.status || code != tt.code {
			t.Errorf("%s = %d %q %s, want %d %q", tt.name, resp.StatusCode, code, body, tt.status, tt.code)
		}

		if tt.status == http.StatusForbidden && !strings.Contains(resp.Header.Get("X-Error-Message"), "permission") {
			t.Errorf(
				"%s: X-Error-Message = %q, want the missing permission",
				tt.name,
				resp.Header.Get("X-Error-Message"),
			)
		}
	}
}
