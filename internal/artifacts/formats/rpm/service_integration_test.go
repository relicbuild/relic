//go:build integration

package rpm

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"relic/internal/artifacts/repository"
	"relic/internal/artifacts/signingkey"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

type rpmFixture struct {
	repos *repository.Service
	keys  *signingkey.Service
	svc   *Service
	clock atomic.Int64
}

func newRPMFixture(t testing.TB, repos ...repository.Repository) *rpmFixture {
	t.Helper()

	log := slog.New(slog.DiscardHandler)
	db := databasetest.NewDB(t)
	f := &rpmFixture{
		repos: repository.NewService(db, objectstoretest.NewMemory(), log),
		keys:  signingkey.New(db, nil),
	}
	f.repos.AllowPrivateUpstreams(true)
	f.svc = NewService(f.repos, f.keys, log)

	for _, r := range repos {
		if err := f.repos.CreateRepository(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}

	f.clock.Store(time.Now().Unix())
	f.svc.now = func() time.Time {
		return time.Unix(f.clock.Load(), 0)
	}

	return f
}

func (f *rpmFixture) repository(t testing.TB, name string) repository.Repository {
	t.Helper()

	r, err := f.repos.GetRepository(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func (f *rpmFixture) deploy(t testing.TB, repo, folder, name string) {
	t.Helper()

	raw := buildRPM(t, testPackage{
		name:    name,
		version: "1.0",
		release: "1",
		arch:    "noarch",
		files: []string{
			"/usr/share/doc/" + name + "/README",
		},
	})

	if _, err := f.repos.Deploy(t.Context(), repository.DeployInput{
		Repository: repo,
		Path:       strings.TrimPrefix(folder+"/"+name+"-1.0-1.noarch.rpm", "/"),
		Body:       bytes.NewReader(raw),
		Size:       int64(len(raw)),
		User:       "test",
	}); err != nil {
		t.Fatal(err)
	}
}

func primaryOf(t *testing.T, files Repodata) map[string]string {
	t.Helper()

	primary := readRepodata(t, files)["primary"]
	if primary.Count != len(primary.Packages) {
		t.Errorf("primary says it has %d packages and lists %d", primary.Count, len(primary.Packages))
	}

	locations := map[string]string{}
	for _, p := range primary.Packages {
		locations[p.Name] = p.Location.Href
	}

	return locations
}

func virtualOf(name string, depth int32, members ...string) repository.Repository {
	return repository.Repository{
		Name:   name,
		Class:  repository.ClassVirtual,
		Format: repository.FormatRPM,
		Config: repository.Config{
			MetadataDepth: depth,
			Virtual: &repository.VirtualConfig{
				Members: members,
			},
		},
	}
}

func localOf(name string, depth int32) repository.Repository {
	return repository.Repository{
		Name:   name,
		Class:  repository.ClassLocal,
		Format: repository.FormatRPM,
		Config: repository.Config{
			MetadataDepth: depth,
		},
	}
}

func TestRepodataServesTheBuiltCopyWhileItRebuilds(t *testing.T) {
	t.Parallel()

	f := newRPMFixture(t, localOf("rpm-local", 0), virtualOf("rpm", 0, "rpm-local"))
	virtual := f.repository(t, "rpm")

	f.deploy(t, "rpm-local", "", "first")

	files, err := f.svc.Repodata(t.Context(), virtual, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 {
		t.Fatalf("the first build lists %v", got)
	}

	f.deploy(t, "rpm-local", "", "second")
	f.clock.Add(31)

	if files, err = f.svc.Repodata(t.Context(), virtual, ""); err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 {
		t.Errorf("expired repodata = %v, want the built copy served while it rebuilds", got)
	}

	f.svc.indexes.Wait()

	if files, err = f.svc.Repodata(t.Context(), virtual, ""); err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 2 {
		t.Errorf("after the rebuild = %v, want both packages", got)
	}
}

func TestRepodataOfAVirtualFollowsItsMetadataDepth(t *testing.T) {
	t.Parallel()

	f := newRPMFixture(t, localOf("rpm-local", 1), virtualOf("rpm", 1, "rpm-local"))
	virtual := f.repository(t, "rpm")

	f.deploy(t, "rpm-local", "f43", "older")
	f.deploy(t, "rpm-local", "f44", "newer")

	if ServesRepodata(virtual, "") || !ServesRepodata(virtual, "f43") {
		t.Errorf("a virtual repository of metadataDepth 1 serves repodata at its root: %v, in f43: %v",
			ServesRepodata(virtual, ""), ServesRepodata(virtual, "f43"))
	}

	files, err := f.svc.Repodata(t.Context(), virtual, "f43")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 || got["older"] != "older-1.0-1.noarch.rpm" {
		t.Errorf("f43 of the virtual lists %v, want only older at older-1.0-1.noarch.rpm", got)
	}
}

type hidingVisibility struct {
	repo, hidden string
}

func (v hidingVisibility) Visible(repoKey, path string) bool {
	return repoKey != v.repo || !strings.HasPrefix(path, v.hidden)
}

func (v hidingVisibility) Restricted(repoKey string) bool { return repoKey == v.repo }

func TestRepodataHidesTheUpstreamPackagesPermissionsHide(t *testing.T) {
	t.Parallel()

	upstreamFiles, err := Build([]Entry{
		entry(t, testPackage{
			name:    "shown",
			version: "1.0",
			release: "1",
			arch:    "noarch",
		}, "Packages/s/shown-1.0-1.noarch.rpm"),
		entry(t, testPackage{
			name:    "hidden",
			version: "1.0",
			release: "1",
			arch:    "noarch",
		}, "Packages/h/hidden-1.0-1.noarch.rpm"),
	}, nil, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := upstreamFiles[strings.TrimPrefix(r.URL.Path, "/repodata/")]; ok {
			_, _ = w.Write(body)
			return
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	f := newRPMFixture(t, repository.Repository{
		Name:   "rpm-remote",
		Class:  repository.ClassRemote,
		Format: repository.FormatRPM,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: upstream.URL,
			},
		},
	}, virtualOf("rpm", 0, "rpm-remote"))
	virtual := f.repository(t, "rpm")

	ctx := repository.WithVisibility(t.Context(), hidingVisibility{
		repo:   "rpm-remote",
		hidden: "Packages/h/",
	})

	files, err := f.svc.Repodata(ctx, virtual, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 || got["shown"] == "" {
		t.Errorf("a caller who may not see Packages/h/ gets %v, want shown only", got)
	}

	for _, kind := range []string{
		"filelists",
		"other",
	} {
		doc := readRepodata(t, files)[kind]

		var names []string
		for _, p := range doc.Packages {
			names = append(names, p.NameAttr)
		}

		if !slices.Equal(names, []string{
			"shown",
		}) || doc.Count != 1 {
			t.Errorf("%s lists %v (count %d), want shown only", kind, names, doc.Count)
		}
	}
}

func TestRepodataMergesTheFilesMembersPublish(t *testing.T) {
	t.Parallel()

	advisory := func(id, name string) string {
		return "<update type=\"security\"><id>" + id + "</id><pkglist><collection><package name=\"" + name +
			"\" version=\"2\" release=\"1\" epoch=\"0\" arch=\"noarch\"/></collection></pkglist></update>"
	}
	group := func(id, name string) string {
		return "<group><id>" + id + "</id><name>" + id + "</name><packagelist><packagereq>" + name +
			"</packagereq></packagelist></group>"
	}

	var ignored []error

	upstreamFiles, err := Build([]Entry{
		entry(t, testPackage{
			name:    "shown",
			version: "1.0",
			release: "1",
			arch:    "noarch",
		}, "Packages/s/shown-1.0-1.noarch.rpm"),
		entry(t, testPackage{
			name:    "hidden",
			version: "1.0",
			release: "1",
			arch:    "noarch",
		}, "Packages/h/hidden-1.0-1.noarch.rpm"),
	}, []UpstreamMetadata{
		{
			Published: PublishedFiles{
				Advisories: []PublishedFile{
					publishedText("updateinfo.xml", "<updates>"+advisory("UP-1", "shown")+advisory("UP-2", "hidden")+
						"</updates>", &ignored),
				},
				Groups: []PublishedFile{
					publishedText("comps.xml", "<comps>"+group("shown-group", "shown")+group("hidden-group", "hidden")+
						"</comps>", &ignored),
				},
			},
		},
	}, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := upstreamFiles[strings.TrimPrefix(r.URL.Path, "/repodata/")]; ok {
			_, _ = w.Write(body)
			return
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	keepsHidden := virtualOf("rpm-keeps", 0, "rpm-local", "rpm-remote")
	keepsHidden.Config.Virtual.LocalOnlyPatterns = []string{
		"hidden",
	}

	f := newRPMFixture(t, localOf("rpm-local", 0), repository.Repository{
		Name:   "rpm-remote",
		Class:  repository.ClassRemote,
		Format: repository.FormatRPM,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: upstream.URL,
			},
		},
	}, virtualOf("rpm", 0, "rpm-local", "rpm-remote"), keepsHidden)

	f.deploy(t, "rpm-local", "", "own")
	f.deploy(t, "rpm-local", "private", "secret")

	for name, body := range map[string]string{
		"lists/comps.xml": "<comps>" + group("own-group", "own") + group("secret-group", "secret") + "</comps>",
		"lists/updateinfo.xml": "<updates>" + advisory("OWN-1", "own") + advisory("OWN-2", "secret") +
			"</updates>",
	} {
		if _, err := f.repos.Deploy(t.Context(), repository.DeployInput{
			Repository: "rpm-local",
			Path:       name,
			Body:       strings.NewReader(body),
			Size:       int64(len(body)),
			User:       "test",
		}); err != nil {
			t.Fatal(err)
		}
	}

	without := func(repo, hidden string) context.Context {
		return repository.WithVisibility(t.Context(), hidingVisibility{
			repo:   repo,
			hidden: hidden,
		})
	}

	if _, err := f.svc.Repodata(t.Context(), f.repository(t, "rpm"), ""); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name       string
		ctx        context.Context //nolint:containedctx // one per case
		repository string
		advisories []string
		groups     []string
	}{
		{
			name:       "a local repository",
			ctx:        t.Context(),
			repository: "rpm-local",
			advisories: []string{
				"OWN-1",
				"OWN-2",
			},
			groups: []string{
				"own-group",
				"secret-group",
			},
		},
		{
			name:       "a caller who may not see a local package",
			ctx:        without("rpm-local", "private/"),
			repository: "rpm-local",
			advisories: []string{
				"OWN-1",
			},
			groups: []string{
				"own-group",
			},
		},
		{
			name:       "a caller who may not see a local package, through the virtual repository",
			ctx:        without("rpm-local", "private/"),
			repository: "rpm",
			advisories: []string{
				"OWN-1",
				"UP-1",
				"UP-2",
			},
			groups: []string{
				"own-group",
				"shown-group",
				"hidden-group",
			},
		},
		{
			name:       "a caller who may not see the uploaded files",
			ctx:        without("rpm-local", "lists/"),
			repository: "rpm-local",
		},
		{
			name:       "a caller who may not see the uploaded files, through the virtual repository",
			ctx:        without("rpm-local", "lists/"),
			repository: "rpm",
			advisories: []string{
				"UP-1",
				"UP-2",
			},
			groups: []string{
				"shown-group",
				"hidden-group",
			},
		},
		{
			name:       "a virtual repository",
			ctx:        t.Context(),
			repository: "rpm",
			advisories: []string{
				"OWN-1",
				"OWN-2",
				"UP-1",
				"UP-2",
			},
			groups: []string{
				"own-group",
				"secret-group",
				"shown-group",
				"hidden-group",
			},
		},
		{
			name:       "a name kept to local members",
			ctx:        t.Context(),
			repository: "rpm-keeps",
			advisories: []string{
				"OWN-1",
				"OWN-2",
				"UP-1",
			},
			groups: []string{
				"own-group",
				"secret-group",
				"shown-group",
			},
		},
		{
			name:       "a caller who may not see a package",
			ctx:        without("rpm-remote", "Packages/h/"),
			repository: "rpm",
			advisories: []string{
				"OWN-1",
				"OWN-2",
				"UP-1",
			},
			groups: []string{
				"own-group",
				"secret-group",
				"shown-group",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			files, err := f.svc.Repodata(tt.ctx, f.repository(t, tt.repository), "")
			if err != nil {
				t.Fatal(err)
			}

			content := publishedContent(t, files)

			for _, id := range []string{
				"OWN-1",
				"OWN-2",
				"UP-1",
				"UP-2",
			} {
				if got := strings.Contains(
					content["updateinfo"],
					">"+id+"<",
				); got != slices.Contains(
					tt.advisories,
					id,
				) {
					t.Errorf("updateinfo has %s: %v", id, got)
				}
			}

			for _, id := range []string{
				"own-group",
				"secret-group",
				"shown-group",
				"hidden-group",
			} {
				if got := strings.Contains(content["group"], "<id>"+id+"</id>"); got != slices.Contains(tt.groups, id) {
					t.Errorf("group has %s: %v", id, got)
				}
			}
		})
	}
}

func TestRepodataServesCallersNoMemberRestrictsFromTheCache(t *testing.T) {
	t.Parallel()

	f := newRPMFixture(t, localOf("rpm-local", 0), virtualOf("rpm", 0, "rpm-local"))
	virtual := f.repository(t, "rpm")
	ctx := repository.WithVisibility(t.Context(), hidingVisibility{
		repo: "another-repository",
	})

	f.deploy(t, "rpm-local", "", "first")

	files, err := f.svc.Repodata(ctx, virtual, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 {
		t.Fatalf("the first build lists %v", got)
	}

	f.deploy(t, "rpm-local", "", "second")

	files, err = f.svc.Repodata(ctx, virtual, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 1 || got["first"] == "" {
		t.Errorf("a second request lists %v, want the cached build", got)
	}
}

func TestRepodataHidesARestrictedLocalMembersPackages(t *testing.T) {
	t.Parallel()

	f := newRPMFixture(t, localOf("rpm-local", 0), virtualOf("rpm", 0, "rpm-local"))
	virtual := f.repository(t, "rpm")

	f.deploy(t, "rpm-local", "", "shown")
	f.deploy(t, "rpm-local", "", "hidden")

	files, err := f.svc.Repodata(t.Context(), virtual, "")
	if err != nil {
		t.Fatal(err)
	}

	if got := primaryOf(t, files); len(got) != 2 {
		t.Fatalf("an unfiltered build lists %v, want both packages", got)
	}

	ctx := repository.WithVisibility(t.Context(), hidingVisibility{
		repo:   "rpm-local",
		hidden: "hidden",
	})

	for range 2 {
		files, err := f.svc.Repodata(ctx, virtual, "")
		if err != nil {
			t.Fatal(err)
		}

		if got := primaryOf(t, files); len(got) != 1 || got["shown"] == "" {
			t.Errorf("a caller who may not see hidden gets %v, want shown only", got)
		}
	}
}

func TestSignAndPublicKeyDuringARotation(t *testing.T) {
	t.Parallel()

	f := newRPMFixture(t)
	rotating := localOf("rpm-rotating", 0)
	rotating.Config.SigningKey, rotating.Config.SecondarySigningKey = "rpm-old", "rpm-new"
	repoMD := []byte("<repomd/>")

	signature, err := f.svc.Sign(t.Context(), rotating, repoMD)
	if err != nil {
		t.Fatal(err)
	}

	public, err := f.svc.PublicKey(t.Context(), rotating)
	if err != nil {
		t.Fatal(err)
	}

	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(public))
	if err != nil || len(ring) != 2 {
		t.Fatalf("repomd.xml.key holds %d keys, %v; want the signing and the secondary key", len(ring), err)
	}

	primary, _, err := f.keys.GPG(t.Context(), "rpm-old")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := openpgp.CheckArmoredDetachedSignature(
		openpgp.EntityList{
			primary,
		},
		bytes.NewReader(repoMD),
		bytes.NewReader(signature),
		nil,
	); err != nil {
		t.Errorf("repomd.xml.asc does not verify with the signing key: %v", err)
	}

	secondary, _, err := f.keys.GPG(t.Context(), "rpm-new")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := openpgp.CheckArmoredDetachedSignature(
		openpgp.EntityList{
			secondary,
		},
		bytes.NewReader(repoMD),
		bytes.NewReader(signature),
		nil,
	); err == nil {
		t.Error("repomd.xml.asc holds a second signature, which dnf cannot parse")
	}
}

func BenchmarkRepodataBurst(b *testing.B) {
	f := newRPMFixture(b, localOf("rpm-local", 0), virtualOf("rpm", 0, "rpm-local"))

	for i := range 100 {
		f.deploy(b, "rpm-local", "", fmt.Sprintf("package%03d", i))
	}

	virtual := f.repository(b, "rpm")

	const parallel = 8

	for b.Loop() {
		f.clock.Add(int64(time.Hour / time.Second))

		var wg sync.WaitGroup
		for range parallel {
			wg.Go(func() {
				if _, err := f.svc.Repodata(b.Context(), virtual, ""); err != nil {
					b.Error(err)
				}
			})
		}

		wg.Wait()
	}
}
