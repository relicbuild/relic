//go:build integration

package release_test

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"relic/internal/artifacts/repository"
	"relic/internal/delivery/release"
)

func TestConcurrentDraftUpdatesKeepEveryArtifact(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	releases, repos, _ := newReleases(t)

	const files = 8

	for i := range files {
		if _, err := repos.Deploy(ctx, repository.DeployInput{
			Repository: "libs",
			Path:       fmt.Sprintf("part-%d.bin", i),
			Body:       strings.NewReader(fmt.Sprintf("part %d", i)),
		}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := releases.Create(ctx, "", release.Spec{
		Name:    "app",
		Version: "2.0",
		Draft:   true,
	}, "admin", release.Access{}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup

	for i := range files {
		wg.Go(func() {
			if _, err := releases.Update(ctx, "", release.Spec{
				Name:    "app",
				Version: "2.0",
				Sources: []release.Source{
					{
						Kind: release.SourceArtifacts,
						Artifacts: []release.ArtifactRef{
							{
								Path: fmt.Sprintf("libs/part-%d.bin", i),
							},
						},
					},
				},
			}, "admin", release.Access{}); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()

	b, err := releases.Get(ctx, "", "app", "2.0")
	if err != nil || len(b.Artifacts) != files {
		t.Errorf(
			"draft after %d concurrent updates has %d artifacts (%v), want every one",
			files,
			len(b.Artifacts),
			err,
		)
	}
}

func TestChangesHoldTheVersionsLock(t *testing.T) {
	t.Parallel()

	spec := release.Spec{
		Name:    "app",
		Version: "3.0",
		Sources: []release.Source{
			{
				Kind: release.SourceArtifacts,
				Artifacts: []release.ArtifactRef{
					{
						Path: "libs/app.bin",
					},
				},
			},
		},
	}

	tests := []struct {
		name    string
		prepare func(t *testing.T, releases *release.Service, repos *repository.Service) func() error
	}{
		{
			name: "create",
			prepare: func(t *testing.T, releases *release.Service, _ *repository.Service) func() error {
				t.Helper()

				return func() error {
					_, err := releases.Create(t.Context(), "", spec, "admin", release.Access{})
					return err
				}
			},
		},
		{
			name: "delete under the default project's name",
			prepare: func(t *testing.T, releases *release.Service, _ *repository.Service) func() error {
				t.Helper()

				if _, err := releases.Create(t.Context(), "", spec, "admin", release.Access{}); err != nil {
					t.Fatal(err)
				}

				return func() error {
					return releases.Delete(t.Context(), release.DefaultProject, "app", "3.0")
				}
			},
		},
		{
			name: "import",
			prepare: func(t *testing.T, releases *release.Service, repos *repository.Service) func() error {
				t.Helper()

				if _, err := releases.Create(t.Context(), "", spec, "admin", release.Access{}); err != nil {
					t.Fatal(err)
				}

				exported, err := releases.Export(t.Context(), "", "app", "3.0", "admin")
				if err != nil {
					t.Fatal(err)
				}

				archive := readItem(t, repos, exported)

				if err := releases.Delete(t.Context(), "", "app", "3.0"); err != nil {
					t.Fatal(err)
				}

				return func() error {
					_, err := releases.Import(t.Context(), bytes.NewReader(archive), int64(len(archive)), "admin")
					return err
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			releases, repos, _ := newReleases(t)
			change := tt.prepare(t, releases, repos)

			held := make(chan struct{})
			unlock := make(chan struct{})
			lockErr := make(chan error, 1)

			go func() {
				lockErr <- repos.WithLock(t.Context(), "release:/app/3.0", func() error {
					close(held)
					<-unlock

					return nil
				})
			}()

			<-held

			changed := make(chan error, 1)

			go func() {
				changed <- change()
			}()

			select {
			case err := <-changed:
				t.Errorf("%s went ahead while another change to the version held its lock (err %v)", tt.name, err)
				close(unlock)
			case <-time.After(2 * time.Second):
				close(unlock)

				if err := <-changed; err != nil {
					t.Fatal(err)
				}
			}

			if err := <-lockErr; err != nil {
				t.Fatal(err)
			}
		})
	}
}
