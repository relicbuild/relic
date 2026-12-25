//go:build integration

package replication

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/database"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

type refusingTarget struct {
	Target

	refused string
	undated string
	deleted []string
}

func (t *refusingTarget) Stat(_ context.Context, path string) (RemoteFile, error) {
	if path == t.undated {
		return RemoteFile{
			Found: true,
		}, nil
	}

	return RemoteFile{
		Found:    true,
		Modified: time.Now().Add(-time.Hour),
	}, nil
}

func (t *refusingTarget) Delete(_ context.Context, path string) error {
	if path == t.refused {
		return errors.New("403 Forbidden")
	}

	t.deleted = append(t.deleted, path)

	return nil
}

func TestPushTombstonesGoesPastARefusedDelete(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := databasetest.NewDB(t)
	log := slog.New(slog.DiscardHandler)

	if err := repository.NewService(db, objectstoretest.NewMemory(), log).CreateRepository(ctx, repository.Repository{
		Name:  "fed",
		Class: repository.ClassLocal,
	}); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"a.txt",
		"b.txt",
		"c.txt",
	} {
		if err := db.PutTombstone(ctx, database.PutTombstoneParams{
			RepoKey: "fed",
			Path:    path,
			Deleted: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	target := &refusingTarget{
		refused: "a.txt",
		undated: "c.txt",
	}
	pusher := NewPusher(db, nil, nil, log)

	n, err := pusher.pushTombstones(ctx, target, Config{
		Repository: "fed",
	})
	if err == nil || !strings.Contains(err.Error(), "a.txt") || !strings.Contains(err.Error(), "c.txt") {
		t.Errorf("pushTombstones = %v, want the refused delete and the file without a modification time", err)
	}

	if n != 1 || len(target.deleted) != 1 || target.deleted[0] != "b.txt" {
		t.Errorf("pushTombstones deleted %d: %v; want b.txt", n, target.deleted)
	}
}

func TestPushKeepsATargetFileWithoutAModificationTime(t *testing.T) {
	t.Parallel()

	pushed, err := (&Pusher{}).pushFile(t.Context(), &refusingTarget{
		undated: "a.txt",
	}, Config{
		Direction: DirectionFederated,
	}, repository.Item{
		Name:     "a.txt",
		Modified: time.Now(),
		Checksums: repository.Checksums{
			SHA1: "da39a3ee5e6b4b0d3255bfef95601890afd80709",
		},
	})
	if pushed || err == nil || !strings.Contains(err.Error(), "modified") {
		t.Errorf("pushFile = %t, %v; want the target's file kept and an error", pushed, err)
	}
}

type partialListingTarget struct {
	Target

	listed     []string
	files      map[string]RemoteFile
	unreadable string
}

func (t *partialListingTarget) Files(context.Context) ([]string, error) {
	return t.listed, nil
}

func (t *partialListingTarget) Stat(_ context.Context, path string) (RemoteFile, error) {
	if path == t.unreadable {
		return RemoteFile{}, errors.New("403 Forbidden")
	}

	return t.files[path], nil
}

func TestPullDeletesOnlyFilesTheTargetReportsMissing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := databasetest.NewDB(t)
	log := slog.New(slog.DiscardHandler)
	repos := repository.NewService(db, objectstoretest.NewMemory(), log)

	if err := repos.CreateRepository(ctx, repository.Repository{
		Name:  "pulled",
		Class: repository.ClassLocal,
	}); err != nil {
		t.Fatal(err)
	}

	target := &partialListingTarget{
		listed: []string{
			"listed.txt",
		},
		files:      map[string]RemoteFile{},
		unreadable: "secret/a.txt",
	}

	for _, path := range []string{
		"gone.txt",
		"listed.txt",
		"secret/a.txt",
		"unlisted.txt",
	} {
		item, err := repos.Deploy(ctx, repository.DeployInput{
			Repository: "pulled",
			Path:       path,
			Body:       strings.NewReader(path),
			User:       "admin",
		})
		if err != nil {
			t.Fatal(err)
		}

		if path != "gone.txt" {
			target.files[path] = RemoteFile{
				Found:     true,
				Checksums: item.Checksums,
				Modified:  item.Modified,
			}
		}
	}

	res, err := NewPusher(db, repos, nil, log).pull(ctx, target, Config{
		Repository:  "pulled",
		Direction:   DirectionPull,
		SyncDeletes: true,
	})
	if err == nil || !strings.Contains(err.Error(), "secret/a.txt") || !strings.Contains(err.Error(), "unlisted.txt") {
		t.Errorf("pull = %v, want the files it kept", err)
	}

	if res.Deleted != 1 || res.Failed != 2 || res.Skipped != 1 {
		t.Errorf("pull = %+v, want 1 deleted, 2 failed and 1 skipped", res)
	}

	for path, wantKept := range map[string]bool{
		"gone.txt":     false,
		"listed.txt":   true,
		"secret/a.txt": true,
		"unlisted.txt": true,
	} {
		_, err := repos.Stat(ctx, "pulled", path)
		if wantKept && err != nil {
			t.Errorf("%s after the pull: %v, want it kept", path, err)
		}

		if !wantKept && !errors.Is(err, repository.ErrNotFound) {
			t.Errorf("%s after the pull: %v, want ErrNotFound", path, err)
		}
	}
}
