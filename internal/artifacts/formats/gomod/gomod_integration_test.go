//go:build integration

package gomod_test

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/artifacts/formats/gomod"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

type hiddenPaths []string

func (h hiddenPaths) Restricted(string) bool { return true }

func (h hiddenPaths) Visible(_, path string) bool { return !slices.Contains(h, path) }

func TestUpstreamAndLocalErrors(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)
	repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), log)
	repos.AllowPrivateUpstreams(true)

	svc := gomod.NewService(repos, log)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/example.com/m/@v/list":
		case "/example.com/m/@v/v1.0.0.info":
			_, _ = io.WriteString(w, "not json")
		case "/example.com/m/@latest":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	remote := repository.Repository{
		Name:   "go-remote",
		Class:  repository.ClassRemote,
		Format: gomod.Format,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: srv.URL,
			},
		},
	}
	local := repository.Repository{
		Name:   "go-local",
		Class:  repository.ClassLocal,
		Format: gomod.Format,
	}

	for _, r := range []repository.Repository{
		remote,
		local,
	} {
		if err := repos.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := svc.Latest(ctx, remote, "example.com/m"); !errors.Is(err, repository.ErrUpstream) {
		t.Errorf("Latest with a failing upstream @latest = %v, want ErrUpstream", err)
	}

	if _, err := svc.Info(ctx, remote, "example.com/m", "v1.0.0"); !errors.Is(err, repository.ErrUpstream) {
		t.Errorf("Info of a malformed upstream .info = %v, want ErrUpstream", err)
	}

	if _, err := repos.Deploy(ctx, repository.DeployInput{
		Repository: "go-local",
		Path:       "example.com/m/@v/v1.0.0.info",
		Body:       strings.NewReader("not json"),
		User:       "admin",
	}); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Info(ctx, local, "example.com/m", "v1.0.0")
	if err == nil || errors.Is(err, repository.ErrUpstream) {
		t.Errorf("Info of a malformed local .info = %v, want an error that is not ErrUpstream", err)
	}

	for file, content := range map[string]string{
		"v1.0.0.zip":  "zip",
		"v1.1.0.zip":  "zip",
		"v1.1.0.info": `{"Version":"v9.9.9","Time":"2026-01-02T03:04:05Z"}`,
	} {
		if _, err := repos.Deploy(ctx, repository.DeployInput{
			Repository: "go-local",
			Path:       "example.com/m/@v/" + file,
			Body:       strings.NewReader(content),
			User:       "admin",
		}); err != nil {
			t.Fatal(err)
		}
	}

	for version, problem := range map[string]string{
		"v1.0.0": "is not JSON",
		"v1.1.0": "names another version",
	} {
		info, err := svc.Info(ctx, local, "example.com/m", version)
		if err != nil || info.Version != version || info.Time.IsZero() {
			t.Errorf("Info of a stored version whose .info %s = %+v, %v; want %s", problem, info, err, version)
		}
	}

	if info, err := svc.Latest(ctx, local, "example.com/m"); err != nil || info.Version != "v1.1.0" {
		t.Errorf("Latest with an unreadable .info = %+v, %v; want v1.1.0", info, err)
	}
}

func TestQueryFollowsTheUpstream(t *testing.T) {
	t.Parallel()

	const (
		first  = "v1.0.1-0.20260101000000-0123456789ab"
		second = "v1.0.1-0.20260201000000-ba9876543210"
	)

	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)
	repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), log)
	repos.AllowPrivateUpstreams(true)

	svc := gomod.NewService(repos, log)

	var (
		head  atomic.Value
		asked atomic.Int32
	)

	head.Store(first)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)

		switch r.URL.Path {
		case "/example.com/!mod/@v/main.info":
			_, _ = fmt.Fprintf(w, `{"Version":%q,"Time":"2026-01-01T00:00:00Z"}`, head.Load())
		case "/example.com/!mod/@v/!release-1.info":
			_, _ = fmt.Fprintf(w, `{"Version":%q,"Time":"2026-01-01T00:00:00Z"}`, first)
		case "/example.com/!mod/@v/candidate.info":
			_, _ = io.WriteString(w, `{"Version":"v1.1.0-RC1","Time":"2026-01-01T00:00:00Z"}`)
		case "/example.com/!mod/@v/list":
			_, _ = io.WriteString(w, "v1.0.0\nv1.1.0-RC1\n")
		case "/example.com/!mod/@v/unreadable.info":
			_, _ = io.WriteString(w, "<html>")
		case "/example.com/!mod/@v/unresolved.info":
			_, _ = io.WriteString(w, `{"Version":"unresolved"}`)
		case "/example.com/!mod/@v/huge.info":
			_, _ = io.WriteString(w, strings.Repeat(" ", 2<<20))
		case "/example.com/!mod/@v/failing.info":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	local := repository.Repository{
		Name:   "go-local",
		Class:  repository.ClassLocal,
		Format: gomod.Format,
	}
	remote := repository.Repository{
		Name:   "go-remote",
		Class:  repository.ClassRemote,
		Format: gomod.Format,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL:                srv.URL,
				CachePeriodSeconds: 1,
			},
		},
	}
	virtual := repository.Repository{
		Name:   "go",
		Class:  repository.ClassVirtual,
		Format: gomod.Format,
		Config: repository.Config{
			Virtual: &repository.VirtualConfig{
				Members: []string{
					local.Name,
					remote.Name,
				},
			},
		},
	}

	for _, r := range []repository.Repository{
		local,
		remote,
		virtual,
	} {
		if err := repos.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		name  string
		repo  repository.Repository
		query string
		want  string
		err   error
	}{
		{
			name:  "a branch through the remote",
			repo:  remote,
			query: "main",
			want:  first,
		},
		{
			name:  "a branch through the virtual",
			repo:  virtual,
			query: "main",
			want:  first,
		},
		{
			name:  "a branch with upper-case letters",
			repo:  virtual,
			query: "!release-1",
			want:  first,
		},
		{
			name:  "an unknown branch",
			repo:  virtual,
			query: "gone",
			err:   gomod.ErrNotFound,
		},
		{
			name:  "a local repository has no upstream",
			repo:  local,
			query: "main",
			err:   gomod.ErrNotFound,
		},
		{
			name:  "an answer that is not JSON",
			repo:  virtual,
			query: "unreadable",
			err:   repository.ErrUpstream,
		},
		{
			name:  "an answer without a version",
			repo:  virtual,
			query: "unresolved",
			err:   repository.ErrUpstream,
		},
		{
			name:  "an answer that is too large",
			repo:  virtual,
			query: "huge",
			err:   repository.ErrUpstream,
		},
		{
			name:  "a failing upstream",
			repo:  virtual,
			query: "failing",
			err:   repository.ErrUpstream,
		},
	} {
		info, err := svc.Query(ctx, tt.repo, "example.com/!mod", tt.query)
		if !errors.Is(err, tt.err) || info.Version != tt.want {
			t.Errorf("%s = %q, %v; want %q, %v", tt.name, info.Version, err, tt.want, tt.err)
		}
	}

	before := asked.Load()

	if _, err := svc.Query(ctx, virtual, "example.com/!mod", "../main"); !errors.Is(err, gomod.ErrNotFound) {
		t.Errorf("an invalid query = %v, want ErrNotFound", err)
	}

	if asked.Load() != before {
		t.Error("the upstream was asked for an invalid query")
	}

	if _, err := repos.Deploy(ctx, repository.DeployInput{
		Repository: local.Name,
		Path:       "example.com/Mod/@v/v1.2.0-!r!c1.zip",
		Body:       strings.NewReader("zip"),
		User:       "admin",
	}); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name     string
		hidden   []string
		versions string
		err      error
	}{
		{
			name:     "a caller who may read everything",
			versions: "v1.0.0 v1.1.0-RC1 v1.2.0-RC1",
		},
		{
			name: "a caller who may not read versions with upper-case letters",
			hidden: []string{
				"example.com/!mod/@v/v1.1.0-!r!c1.zip",
				"example.com/Mod/@v/v1.2.0-!r!c1.zip",
			},
			versions: "v1.0.0",
			err:      gomod.ErrNotFound,
		},
	} {
		visible := repository.WithVisibility(ctx, hiddenPaths(tt.hidden))

		versions, err := svc.List(visible, virtual, "example.com/!mod")
		if err != nil || strings.Join(versions, " ") != tt.versions {
			t.Errorf("versions for %s = %v, %v; want %s", tt.name, versions, err, tt.versions)
		}

		if _, err := svc.Query(visible, virtual, "example.com/!mod", "candidate"); !errors.Is(err, tt.err) {
			t.Errorf("branch at v1.1.0-RC1 for %s = %v, want %v", tt.name, err, tt.err)
		}
	}

	head.Store(second)

	deadline := time.Now().Add(20 * time.Second)

	for {
		info, err := svc.Query(ctx, virtual, "example.com/!mod", "main")
		if err != nil {
			t.Fatal(err)
		}

		if info.Version == second {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("the branch stays at %s after its upstream moved", info.Version)
		}

		time.Sleep(200 * time.Millisecond)
	}
}
