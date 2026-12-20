//go:build integration

package terraform_test

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/artifacts/formats/terraform"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

func TestRemoteProviderArchives(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)
	repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), log)
	repos.AllowPrivateUpstreams(true)

	svc := terraform.NewService(repos, log)

	var queries atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			queries.Add(1)
		}

		switch r.URL.Path {
		case "/v1/providers/hashicorp/random/versions":
			_, _ = io.WriteString(w, `{"versions":[{"version":"1.0.0","platforms":[`+
				`{"os":"linux","arch":"amd64"},{"os":"darwin","arch":"arm64"}]}]}`)
		case "/v1/providers/hashicorp/random/1.0.0/download/linux/amd64":
			_, _ = io.WriteString(w, `{"filename":"terraform-provider-random_1.0.0_linux_amd64.zip",`+
				`"download_url":"https://releases.example/random.zip","shasum":"`+strings.Repeat("a", 64)+`"}`)
		case "/v1/providers/hashicorp/random/1.0.0/download/darwin/arm64":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	upstream, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	r := repository.Repository{
		Name:   "terraform-remote",
		Class:  repository.ClassRemote,
		Format: repository.FormatTerraform,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: srv.URL,
			},
		},
	}
	if err := repos.CreateRepository(ctx, r); err != nil {
		t.Fatal(err)
	}

	a := terraform.Address{
		Hostname:  upstream.Hostname(),
		Namespace: "hashicorp",
		Type:      "random",
	}

	if archives, err := svc.Archives(ctx, r, a, "1.0.0"); !errors.Is(err, repository.ErrUpstream) {
		t.Errorf("Archives with one platform's download failing = %v, %v; want ErrUpstream", archives, err)
	}

	_, err = svc.Package(ctx, r, a, "terraform-provider-random_1.0.0_linux?x=y_amd64.zip")
	if !errors.Is(err, terraform.ErrNotFound) {
		t.Errorf("Package with a query in its platform = %v, want ErrNotFound", err)
	}

	if n := queries.Load(); n != 0 {
		t.Errorf("the upstream got %d requests with a query string", n)
	}
}

func TestRemoteProviderPackageFollowsItsRegistry(t *testing.T) {
	t.Parallel()

	const filename = "terraform-provider-random_1.0.0_linux_amd64.zip"

	type registry struct {
		url, content string
		status       int
	}

	for _, tt := range []struct {
		name          string
		before, after registry
		// age is how old the cached documents are at the second download.
		age time.Duration
		// missing is whether the first download fails.
		missing bool
		// asked is how often the registry is asked for the document, when not 2.
		asked int32
		err   error
	}{
		{
			name: "an expired URL within the cache period",
			before: registry{
				url:    "/expired.zip",
				status: http.StatusForbidden,
			},
			after: registry{
				url:     "/current.zip",
				content: "provider",
			},
			age:     10 * time.Minute,
			missing: true,
		},
		{
			name: "an expired URL that answers not found",
			before: registry{
				url:    "/expired.zip",
				status: http.StatusNotFound,
			},
			after: registry{
				url:     "/current.zip",
				content: "provider",
			},
			age:     10 * time.Minute,
			missing: true,
		},
		{
			name: "a version published again",
			before: registry{
				url:     "/random.zip",
				content: "first",
			},
			after: registry{
				url:     "/random.zip",
				content: "second",
			},
			age: 3 * time.Hour,
		},
		{
			name: "a URL that stays expired",
			before: registry{
				url:    "/expired.zip",
				status: http.StatusForbidden,
			},
			after: registry{
				url:    "/expired.zip",
				status: http.StatusForbidden,
			},
			age:     10 * time.Minute,
			missing: true,
			err:     terraform.ErrNotFound,
		},
		{
			name: "an archive host that is down",
			before: registry{
				url:    "/expired.zip",
				status: http.StatusForbidden,
			},
			after: registry{
				url:    "/expired.zip",
				status: http.StatusServiceUnavailable,
			},
			age:     10 * time.Minute,
			missing: true,
			asked:   1,
			err:     repository.ErrUnavailable,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			log := slog.New(slog.DiscardHandler)
			db := databasetest.NewDB(t)
			repos := repository.NewService(db, objectstoretest.NewMemory(), log)
			repos.AllowPrivateUpstreams(true)

			svc := terraform.NewService(repos, log)

			var (
				current atomic.Pointer[registry]
				asked   atomic.Int32
			)

			current.Store(&tt.before)

			var srv *httptest.Server

			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				now := current.Load()

				switch r.URL.Path {
				case "/v1/providers/hashicorp/random/1.0.0/download/linux/amd64":
					asked.Add(1)

					_, _ = fmt.Fprintf(
						w,
						`{"filename":%q,"download_url":%q,"shasum":"%x"}`,
						filename,
						srv.URL+now.url,
						sha256.Sum256([]byte(now.content)),
					)
				case now.url:
					w.WriteHeader(cmp.Or(now.status, http.StatusOK))

					_, _ = io.WriteString(w, now.content)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			upstream, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}

			r := repository.Repository{
				Name:   "terraform-remote",
				Class:  repository.ClassRemote,
				Format: repository.FormatTerraform,
				Config: repository.Config{
					Remote: &repository.RemoteConfig{
						URL: srv.URL,
					},
				},
			}
			if err := repos.CreateRepository(ctx, r); err != nil {
				t.Fatal(err)
			}

			a := terraform.Address{
				Hostname:  upstream.Hostname(),
				Namespace: "hashicorp",
				Type:      "random",
			}

			if _, err := svc.Package(ctx, r, a, filename); errors.Is(err, terraform.ErrNotFound) != tt.missing {
				t.Fatalf("first download = %v, want it missing: %t", err, tt.missing)
			}

			current.Store(&tt.after)
			databasetest.AgeItems(t, db, tt.age)

			item, err := svc.Package(ctx, r, a, filename)
			if !errors.Is(err, tt.err) {
				t.Fatalf("second download = %v, want %v", err, tt.err)
			}

			if n, want := asked.Load(), cmp.Or(tt.asked, 2); n != want {
				t.Errorf("the registry was asked %d times, want %d", n, want)
			}

			if tt.err != nil {
				return
			}

			if want := fmt.Sprintf("%x", sha256.Sum256([]byte(tt.after.content))); item.Checksums.SHA256 != want {
				t.Errorf("second download has checksum %s, want %s", item.Checksums.SHA256, want)
			}
		})
	}
}
