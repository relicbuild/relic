//go:build integration

package nuget_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/artifacts/formats/nuget"
	"relic/internal/artifacts/repository"
)

func TestVulnerabilitiesOfTheUpstream(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	repos, svc, _, local := newNuGet(t)
	repos.AllowPrivateUpstreams(true)

	var (
		updated atomic.Value
		pages   atomic.Int32
	)

	updated.Store("2026-01-01T00:00:00.0000000Z")

	serve := func(documents map[string]string) *httptest.Server {
		var upstream *httptest.Server

		upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			document, ok := documents[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}

			if r.URL.Path == "/base.json" {
				pages.Add(1)
			}

			_, _ = io.WriteString(w, strings.NewReplacer(
				"{upstream}",
				upstream.URL,
				"{updated}",
				updated.Load().(string),
			).Replace(document))
		}))
		t.Cleanup(upstream.Close)

		return upstream
	}

	audited := serve(map[string]string{
		"/index.json":      `{"resources":[{"@id":"{upstream}/vulnerabilities","@type":"VulnerabilityInfo/6.7.0"}]}`,
		"/vulnerabilities": `[{"@name":"base","@id":"{upstream}/base.json","@updated":"{updated}"}]`,
		"/base.json":       `{"newtonsoft.json":[{"url":"https://example.com/a","severity":2,"versions":"(, 13.0.1)"},` + `{"url":"javascript:alert(1)","severity":2,"versions":"(, 13.0.1)"}],"acme.core":[{"url":"https://example.com/b","severity":1,"versions":"[1.0.0]"}],"../x":[{"url":"https://example.com/c"}]}`,
	})
	unaudited := serve(map[string]string{
		"/index.json": `{"resources":[]}`,
	})
	broken := serve(map[string]string{
		"/index.json":      `{"resources":[{"@id":"{upstream}/vulnerabilities","@type":"VulnerabilityInfo/6.7.0"}]}`,
		"/vulnerabilities": `[{"@name":"base","@id":"file:///etc/passwd","@updated":"{updated}"}]`,
	})

	remote := func(name string, upstream *httptest.Server) repository.Repository {
		return repository.Repository{
			Name:   name,
			Class:  repository.ClassRemote,
			Format: nuget.Format,
			Config: repository.Config{
				Remote: &repository.RemoteConfig{
					URL: upstream.URL,
				},
			},
		}
	}
	virtual := func(name string, localOnly []string, members ...string) repository.Repository {
		return repository.Repository{
			Name:   name,
			Class:  repository.ClassVirtual,
			Format: nuget.Format,
			Config: repository.Config{
				Virtual: &repository.VirtualConfig{
					Members:           members,
					LocalOnlyPatterns: localOnly,
				},
			},
		}
	}

	repositories := map[string]repository.Repository{
		local.Name: local,
	}

	for _, r := range []repository.Repository{
		remote("audited", audited),
		remote("unaudited", unaudited),
		remote("broken", broken),
		virtual("all", nil, local.Name, "unaudited", "audited"),
		virtual("kept", []string{
			"Acme.*",
		}, local.Name, "audited"),
		virtual("local-members", nil, local.Name),
	} {
		if err := repos.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}

		repositories[r.Name] = r
	}

	newtonsoft := []nuget.Vulnerability{
		{
			URL:      "https://example.com/a",
			Severity: 2,
			Versions: "(, 13.0.1)",
		},
	}
	acme := []nuget.Vulnerability{
		{
			URL:      "https://example.com/b",
			Severity: 1,
			Versions: "[1.0.0]",
		},
	}

	for _, tt := range []struct {
		repo          string
		isInIndex     bool
		err           error
		vulnerability map[string][]nuget.Vulnerability
	}{
		{
			repo:      "audited",
			isInIndex: true,
			vulnerability: map[string][]nuget.Vulnerability{
				"newtonsoft.json": newtonsoft,
				"acme.core":       acme,
			},
		},
		{
			repo:      "all",
			isInIndex: true,
			vulnerability: map[string][]nuget.Vulnerability{
				"newtonsoft.json": newtonsoft,
				"acme.core":       acme,
			},
		},
		{
			repo:      "kept",
			isInIndex: true,
			vulnerability: map[string][]nuget.Vulnerability{
				"newtonsoft.json": newtonsoft,
			},
		},
		{
			repo: "unaudited",
			err:  nuget.ErrNotFound,
		},
		{
			repo: local.Name,
			err:  nuget.ErrNotFound,
		},
		{
			repo: "local-members",
			err:  nuget.ErrNotFound,
		},
		{
			repo:      "broken",
			isInIndex: true,
			err:       repository.ErrUpstream,
		},
	} {
		r := repositories[tt.repo]

		if got := svc.HasVulnerabilities(ctx, r); got != tt.isInIndex {
			t.Errorf("HasVulnerabilities(%s) = %v, want %v", tt.repo, got, tt.isInIndex)
		}

		listed, err := svc.VulnerabilityPages(ctx, r)
		if !errors.Is(err, tt.err) {
			t.Errorf("VulnerabilityPages(%s) = %v, want %v", tt.repo, err, tt.err)
		}

		if tt.err != nil {
			continue
		}

		if len(listed) != 1 || !listed[0].Updated.Equal(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("VulnerabilityPages(%s) = %+v, want one page with the upstream's date", tt.repo, listed)
			continue
		}

		got, err := svc.Vulnerabilities(ctx, r, listed[0].ID)
		if err != nil || !reflect.DeepEqual(got, tt.vulnerability) {
			t.Errorf("Vulnerabilities(%s) = %+v, %v; want %+v", tt.repo, got, err, tt.vulnerability)
		}

		if _, err := svc.Vulnerabilities(ctx, r, "base"); !errors.Is(err, nuget.ErrNotFound) {
			t.Errorf("an unknown page of %s = %v, want ErrNotFound", tt.repo, err)
		}
	}

	if n := pages.Load(); n != 1 {
		t.Errorf("the upstream's page was fetched %d times, want once", n)
	}
}
