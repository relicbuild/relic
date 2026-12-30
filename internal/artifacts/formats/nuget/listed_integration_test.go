//go:build integration

package nuget_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"relic/internal/artifacts/formats/nuget"
	"relic/internal/artifacts/repository"
)

func TestVersionsUnlistedUpstream(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	repos, svc, _, local := newNuGet(t)
	repos.AllowPrivateUpstreams(true)

	flat := map[string]string{
		"paged":   `{"versions":["1.0.0","1.1.0","2.0.0"]}`,
		"gone":    `{"versions":["1.0.0"]}`,
		"partial": `{"versions":["1.0.0","1.1.0"]}`,
		"broken":  `{"versions":["1.0.0"]}`,
	}
	documents := map[string]string{
		"/index.json": `{"resources":[{"@id":"{upstream}/query","@type":"SearchQueryService"},` +
			`{"@id":"{upstream}/old/","@type":"RegistrationsBaseUrl"},` +
			`{"@id":"{upstream}/registration/","@type":"RegistrationsBaseUrl/3.6.0"}]}`,
		"/query": `{"totalHits":0,"data":[]}`,
		"/registration/paged/index.json": `{"items":[{"@id":"{upstream}/registration/paged/first.json"},` +
			`{"items":[{"catalogEntry":{"version":"2.0.0+build","listed":true,"vulnerabilities":"none","deprecation":[]}}]}]}`,
		"/registration/paged/first.json": `{"items":[{"catalogEntry":{"version":"1.0",` +
			`"vulnerabilities":[{"advisoryUrl":"https://example.com/a","severity":"2"},` +
			`{"advisoryUrl":"https://example.com/b","severity":3},` +
			`{"advisoryUrl":"javascript:alert(1)","severity":"2"},{"advisoryUrl":"https://example.com/c","severity":"high"}],` +
			`"deprecation":{"reasons":["Legacy","CriticalBugs"],"message":"Use Paged.New","alternatePackage":{"id":"Paged.New","range":"*"}}}},` +
			`{"catalogEntry":{"version":"1.1.0","listed":false,` +
			`"deprecation":{"reasons":["Other"],"alternatePackage":{"id":"../x","range":"*"}}}}]}`,
		"/registration/gone/index.json": `{"items":[{"items":[{"catalogEntry":{"version":"1.0.0","listed":false,` +
			`"vulnerabilities":[{"advisoryUrl":"https://example.com/a","severity":"2"}],"deprecation":{"reasons":["Legacy"]}}}]}]}`,
		"/registration/partial/index.json": `{"items":[{"items":[{"catalogEntry":{"version":"1.0.0","listed":false}},` +
			`{"catalogEntry":{"version":"1.1.0","listed":true}}]}]}`,
		"/registration/broken/index.json": `{"items":[{"@id":"file:///etc/passwd"}]}`,
	}

	for id, versions := range flat {
		documents["/flatcontainer/"+id+"/index.json"] = versions
	}

	packages := map[string][]byte{
		"/flatcontainer/gone/1.0.0/gone.1.0.0.nupkg":       nupkgOf(t, "Gone", "1.0.0"),
		"/flatcontainer/partial/1.0.0/partial.1.0.0.nupkg": nupkgOf(t, "Partial", "1.0.0"),
		"/flatcontainer/partial/1.1.0/partial.1.1.0.nupkg": nupkgOf(t, "Partial", "1.1.0"),
	}

	var upstream *httptest.Server

	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if document, ok := documents[r.URL.Path]; ok {
			_, _ = io.WriteString(w, strings.ReplaceAll(document, "{upstream}", upstream.URL))
			return
		}

		if body, ok := packages[r.URL.Path]; ok {
			_, _ = w.Write(body)
			return
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	remote := repository.Repository{
		Name:   "nuget-remote",
		Class:  repository.ClassRemote,
		Format: nuget.Format,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: upstream.URL,
			},
		},
	}
	virtual := repository.Repository{
		Name:   "nuget",
		Class:  repository.ClassVirtual,
		Format: nuget.Format,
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
		remote,
		virtual,
	} {
		if err := repos.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		id   string
		repo repository.Repository
		want []nuget.RegisteredVersion
	}{
		{
			id:   "Paged",
			repo: remote,
			want: []nuget.RegisteredVersion{
				{
					Version: "1.0.0",
					Listed:  true,
					Vulnerabilities: []nuget.VersionVulnerability{
						{
							AdvisoryURL: "https://example.com/a",
							Severity:    "2",
						},
						{
							AdvisoryURL: "https://example.com/b",
							Severity:    "3",
						},
					},
					Deprecation: &nuget.Deprecation{
						Reasons: []string{
							"Legacy",
							"CriticalBugs",
						},
						Message: "Use Paged.New",
						AlternatePackage: &nuget.AlternatePackage{
							ID:    "Paged.New",
							Range: "*",
						},
					},
				},
				{
					Version: "1.1.0",
					Deprecation: &nuget.Deprecation{
						Reasons: []string{
							"Other",
						},
					},
				},
				{
					Version: "2.0.0",
					Listed:  true,
				},
			},
		},
		{
			id:   "Gone",
			repo: virtual,
			want: []nuget.RegisteredVersion{
				{
					Version: "1.0.0",
					Vulnerabilities: []nuget.VersionVulnerability{
						{
							AdvisoryURL: "https://example.com/a",
							Severity:    "2",
						},
					},
					Deprecation: &nuget.Deprecation{
						Reasons: []string{
							"Legacy",
						},
					},
				},
			},
		},
		{
			id:   "Broken",
			repo: virtual,
			want: []nuget.RegisteredVersion{
				{
					Version: "1.0.0",
					Listed:  true,
				},
			},
		},
	} {
		got, err := svc.RegisteredVersions(ctx, tt.repo, tt.id)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("versions of %s in %s = %+v, %v; want %+v", tt.id, tt.repo.Name, got, err, tt.want)
		}
	}

	entries, err := svc.V2Entries(ctx, virtual, "Partial")
	if err != nil || len(entries) != 2 || !entries[0].Unlisted || entries[1].Unlisted {
		t.Errorf("V2Entries = %+v, %v; want 1.0.0 unlisted and 1.1.0 listed", entries, err)
	}

	for id, versions := range map[string][]string{
		"gone": {
			"1.0.0",
		},
		"partial": {
			"1.0.0",
			"1.1.0",
		},
	} {
		for _, version := range versions {
			if _, err := svc.Package(ctx, virtual, id, version); err != nil {
				t.Fatalf("fetch %s %s, which its upstream still serves: %v", id, version, err)
			}
		}
	}

	results, total, err := svc.Search(ctx, virtual, "", 0, 20)
	if err != nil || total != 1 || len(results) != 1 || results[0].ID != "Partial" ||
		!slices.Equal(results[0].Versions, []string{
			"1.1.0",
		}) {
		t.Errorf("Search = %+v, %d, %v; want only Partial 1.1.0", results, total, err)
	}

	if err := pushPackage(t, svc, nupkgOf(t, "Gone", "1.0.0")); err != nil {
		t.Fatal(err)
	}

	got, err := svc.RegisteredVersions(ctx, virtual, "Gone")
	if err != nil || len(got) != 1 || !got[0].Listed || got[0].Vulnerabilities != nil || got[0].Deprecation != nil {
		t.Errorf("a version published to the local member = %+v, %v; want it listed and nothing else", got, err)
	}

	if results, _, err := svc.Search(ctx, virtual, "gone", 0, 20); err != nil || len(results) != 1 {
		t.Errorf("Search for a version published to the local member = %+v, %v; want it", results, err)
	}
}
