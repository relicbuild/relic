//go:build integration

package alpine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"relic/internal/artifacts/repository"
	"relic/internal/artifacts/signingkey"
	"relic/internal/platform/database"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

var errListChildren = errors.New("injected listing failure")

type failingListing struct {
	database.Querier

	repository string
}

func (q *failingListing) ListChildren(
	ctx context.Context,
	arg database.ListChildrenParams,
) ([]database.Item, error) {
	if arg.RepoKey == q.repository {
		return nil, errListChildren
	}

	return q.Querier.ListChildren(ctx, arg)
}

func TestIndexOfAVirtualWithAFailingMember(t *testing.T) {
	t.Parallel()

	const dir = "v3.21/main/x86_64"

	remotePackage := Package{
		Name:    "remote",
		Version: "1.0-r0",
		Arch:    "x86_64",
	}

	upstreamIndex, err := Index([]string{
		remotePackage.Stanza(),
	}, "upstream", nil, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name           string
		upstreamStatus int
		failingMember  string
		wantErr        error
		wantPackages   []string
	}{
		{
			name:           "no failure",
			upstreamStatus: http.StatusOK,
			wantPackages: []string{
				"hello",
				"remote",
			},
		},
		{
			name:           "a local member that cannot be listed",
			upstreamStatus: http.StatusOK,
			failingMember:  "alpine-local",
			wantErr:        errListChildren,
		},
		{
			name:           "a remote member whose upstream fails",
			upstreamStatus: http.StatusInternalServerError,
			wantPackages: []string{
				"hello",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/"+dir+"/"+IndexFile {
					http.NotFound(w, r)
					return
				}

				w.WriteHeader(tc.upstreamStatus)

				if tc.upstreamStatus == http.StatusOK {
					_, _ = w.Write(upstreamIndex)
				}
			}))
			t.Cleanup(upstream.Close)

			ctx := t.Context()
			log := slog.New(slog.DiscardHandler)
			db := databasetest.NewDB(t)
			repos := repository.NewService(db, objectstoretest.NewMemory(), log)
			repos.AllowPrivateUpstreams(true)

			svc := NewService(repos, signingkey.New(db, nil), log)

			for _, r := range []repository.Repository{
				{
					Name:   "alpine-local",
					Class:  repository.ClassLocal,
					Format: Format,
				},
				{
					Name:   "alpine-remote",
					Class:  repository.ClassRemote,
					Format: Format,
					Config: repository.Config{
						Remote: &repository.RemoteConfig{
							URL: upstream.URL,
						},
					},
				},
				{
					Name:   "alpine",
					Class:  repository.ClassVirtual,
					Format: Format,
					Config: repository.Config{
						Virtual: &repository.VirtualConfig{
							Members: []string{
								"alpine-local",
								"alpine-remote",
							},
						},
					},
				},
			} {
				if err := repos.CreateRepository(ctx, r); err != nil {
					t.Fatal(err)
				}
			}

			apk, _ := apkOf(t, pkginfo)
			if _, err := repos.Deploy(ctx, repository.DeployInput{
				Repository: "alpine-local",
				Path:       dir + "/hello-1.0-r0.apk",
				Body:       bytes.NewReader(apk),
				User:       "admin",
			}); err != nil {
				t.Fatal(err)
			}

			virtual, err := repos.GetRepository(ctx, "alpine")
			if err != nil {
				t.Fatal(err)
			}

			db.Querier = &failingListing{
				Querier:    db.Querier,
				repository: tc.failingMember,
			}

			index, err := svc.Index(ctx, virtual, dir)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Index error = %v, want %v", err, tc.wantErr)
			}

			if tc.wantErr != nil {
				return
			}

			stanzas, err := Stanzas(bytes.NewReader(index))
			if err != nil {
				t.Fatal(err)
			}

			var packages []string
			for _, stanza := range stanzas {
				packages = append(packages, field(stanza, "P"))
			}

			slices.Sort(packages)

			if !slices.Equal(packages, tc.wantPackages) {
				t.Errorf(
					"the index lists %s, want %s",
					strings.Join(packages, ", "),
					strings.Join(tc.wantPackages, ", "),
				)
			}
		})
	}
}
