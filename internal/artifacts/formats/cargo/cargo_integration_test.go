//go:build integration

package cargo

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

type recordCount struct {
	records atomic.Int64
}

func (h *recordCount) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordCount) Handle(context.Context, slog.Record) error {
	h.records.Add(1)

	return nil
}

func (h *recordCount) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *recordCount) WithGroup(string) slog.Handler { return h }

func TestSimultaneousPublishesOfOneVersionStoreItOnce(t *testing.T) {
	t.Parallel()

	const publishes = 8

	ctx := t.Context()
	repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), slog.New(slog.DiscardHandler))
	svc := NewService(repos, slog.New(slog.DiscardHandler))

	if err := repos.CreateRepository(ctx, repository.Repository{
		Name:   "cargo-local",
		Class:  repository.ClassLocal,
		Format: Format,
	}); err != nil {
		t.Fatal(err)
	}

	var (
		wg              sync.WaitGroup
		stored, refused atomic.Int64
	)

	start := make(chan struct{})
	meta := `{"name":"demo","vers":"1.0.0","deps":[],"features":{},"links":null}`

	for i := range publishes {
		wg.Go(func() {
			<-start

			_, err := svc.Publish(ctx, "cargo-local", publishBody(meta, []byte("crate "+strconv.Itoa(i))), "admin")

			switch {
			case err == nil:
				stored.Add(1)
			case errors.Is(err, ErrExists):
				refused.Add(1)
			default:
				t.Errorf("publish %d: %v", i, err)
			}
		})
	}

	close(start)
	wg.Wait()

	if stored.Load() != 1 || refused.Load() != publishes-1 {
		t.Errorf("stored %d and refused %d publishes, want 1 and %d", stored.Load(), refused.Load(), publishes-1)
	}
}

func TestSearchRepositoriesReadsOnlyThePageOfCrates(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logged := &recordCount{}
	repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), slog.New(slog.DiscardHandler))
	svc := NewService(repos, slog.New(logged))
	local := repository.Repository{
		Name:   "cargo-local",
		Class:  repository.ClassLocal,
		Format: Format,
	}

	if err := repos.CreateRepository(ctx, local); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"aaa_crate",
		"zzz_crate",
	} {
		meta := `{"name":"` + name + `","vers":"1.0.0","deps":[],"features":{},"links":null}`
		if _, err := svc.Publish(ctx, local.Name, publishBody(meta, []byte(name)), "admin"); err != nil {
			t.Fatal(err)
		}
	}

	unreadable, err := repos.FilesWithProperty(ctx, local.Name, propIndexName, "zzz_crate")
	if err != nil || len(unreadable) != 1 {
		t.Fatalf("files of zzz_crate = %v, %v", unreadable, err)
	}

	if err := repos.SetProperties(ctx, unreadable[0], repository.Properties{
		propIndex: {
			"not an index line",
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	hits, total, err := svc.SearchRepositories(ctx, local, "crate", 1)
	if err != nil || len(hits) != 1 || hits[0].Name != "aaa_crate" || total != 2 {
		t.Errorf("first page = %+v of %d, %v; want aaa_crate of 2", hits, total, err)
	}

	if logged.records.Load() != 0 {
		t.Errorf("a page of one crate read the versions of a crate after it (%d warnings)", logged.records.Load())
	}

	hits, total, err = svc.SearchRepositories(ctx, local, "crate", 10)
	if err != nil || len(hits) != 1 || total != 1 {
		t.Errorf("every match = %+v of %d, %v; want the crate with a readable version alone", hits, total, err)
	}
}

func TestPublishRefusesNamesThatLookLikeAnotherCrate(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		crate   string
		deleted bool
		want    error
	}{
		{
			name:  "another case",
			crate: "TC-Low",
			want:  ErrNameUsed,
		},
		{
			name:  "_ in place of -",
			crate: "tc_low",
			want:  ErrNameUsed,
		},
		{
			name:  "another case and _ in place of -",
			crate: "Tc_Low",
			want:  ErrNameUsed,
		},
		{
			name:  "the same name",
			crate: "tc-low",
		},
		{
			name:  "another name",
			crate: "tc-lower",
		},
		{
			name:    "the name of a deleted crate in another case",
			crate:   "TC_LOW",
			deleted: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			log := slog.New(slog.DiscardHandler)
			repos := repository.NewService(databasetest.NewDB(t), objectstoretest.NewMemory(), log)
			svc := NewService(repos, log)

			if err := repos.CreateRepository(ctx, repository.Repository{
				Name:   "cargo-local",
				Class:  repository.ClassLocal,
				Format: Format,
			}); err != nil {
				t.Fatal(err)
			}

			publish := func(name, version string) error {
				meta := `{"name":"` + name + `","vers":"` + version + `","deps":[],"features":{},"links":null}`
				_, err := svc.Publish(ctx, "cargo-local", publishBody(meta, []byte(name+version)), "admin")

				return err
			}

			if err := publish("tc-low", "0.1.0"); err != nil {
				t.Fatal(err)
			}

			if tt.deleted {
				if err := repos.Delete(ctx, "cargo-local", CratePath("tc-low", "0.1.0")); err != nil {
					t.Fatal(err)
				}
			}

			if err := publish(tt.crate, "9.0.0"); !errors.Is(err, tt.want) {
				t.Errorf("publish %s next to tc-low = %v, want %v", tt.crate, err, tt.want)
			}
		})
	}
}
