//go:build integration

package buildinfo_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"relic/internal/access/auth"
	"relic/internal/access/project"
	"relic/internal/artifacts/repository"
	"relic/internal/delivery/buildinfo"
	"relic/internal/platform/database"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

type jsonFormat struct{}

func (jsonFormat) Parse(raw []byte) (buildinfo.Document, error) {
	var doc buildinfo.Document

	err := json.Unmarshal(raw, &doc)

	return doc, err
}

func (jsonFormat) Render(doc buildinfo.Document) ([]byte, error) {
	return json.Marshal(doc)
}

func (jsonFormat) Prepare(
	_ context.Context,
	raw []byte,
	_ func(ctx context.Context, sha1 string) (string, bool, error),
) ([]byte, error) {
	return raw, nil
}

func (jsonFormat) Path(name, number string, _ time.Time) string {
	return name + "/" + number + ".json"
}

func newService(t *testing.T) (*buildinfo.Service, *repository.Service, *database.DB) {
	t.Helper()

	db := databasetest.NewDB(t)

	blobs, err := objectstore.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.DiscardHandler)
	repos := repository.NewService(db, blobs, log)

	return buildinfo.NewService(db, repos, jsonFormat{}, log), repos, db
}

func run(number string, started time.Time) buildinfo.Document {
	return buildinfo.Document{
		Name:    "app",
		Number:  number,
		Started: started,
		Modules: []buildinfo.Module{
			{
				ID: "app:1",
				Dependencies: []buildinfo.Dependency{
					{
						ID:   "lib:1",
						SHA1: "da39a3ee5e6b4b0d3255bfef95601890afd80709",
					},
				},
			},
		},
	}
}

func TestPublishLeavesNoFileWhenTheRecordFails(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, db := newService(t)

	rows, err := db.Query(ctx, "DROP TABLE build_dependencies")
	if err != nil {
		t.Fatal(err)
	}

	rows.Close()

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if err := builds.PublishDocument(ctx, "", run("1", time.Now()), "admin"); err == nil {
		t.Fatal("PublishDocument succeeded without the dependencies table")
	}

	if _, err := repos.Stat(ctx, builds.Repository(""), "app/1.json"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("Stat of the build-info file = %v; want ErrNotFound", err)
	}
}

func TestDeleteRemovesTheRunsItEmptiedBeforeAHeldOne(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)
	now := time.Now()

	for _, doc := range []buildinfo.Document{
		run("1", now.Add(-time.Hour)),
		run("2", now),
	} {
		if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
			t.Fatal(err)
		}
	}

	if err := repos.PutHold(ctx, builds.Repository(""), "app/1.json", "legal", "admin"); err != nil {
		t.Fatal(err)
	}

	err := builds.Delete(
		ctx,
		"",
		"app",
		nil,
		true,
		false,
		func(repository.Item, auth.Action) bool {
			return true
		},
	)
	if !errors.Is(err, repository.ErrHeld) {
		t.Fatalf("Delete = %v; want ErrHeld", err)
	}

	runs, err := builds.Runs(ctx, "", "app")
	if err != nil {
		t.Fatal(err)
	}

	if len(runs) != 1 || runs[0].Number != "1" {
		t.Errorf("runs after Delete = %+v; want only the held run 1", runs)
	}
}

func deployFile(t *testing.T, repos *repository.Service, repo, path, content string) repository.Item {
	t.Helper()

	return deployTagged(t, repos, repo, path, content, nil)
}

func deployTagged(
	t *testing.T,
	repos *repository.Service,
	repo, path, content string,
	props repository.Properties,
) repository.Item {
	t.Helper()

	if _, err := repos.GetRepository(t.Context(), repo); errors.Is(err, repository.ErrRepositoryNotFound) {
		err := repos.CreateRepository(t.Context(), repository.Repository{
			Name:   repo,
			Class:  repository.ClassLocal,
			Format: repository.FormatGeneric,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	it, err := repos.Deploy(t.Context(), repository.DeployInput{
		Repository: repo,
		Path:       path,
		Body:       strings.NewReader(content),
		Props:      props,
		User:       "admin",
	})
	if err != nil {
		t.Fatal(err)
	}

	return it
}

func producing(number string, started time.Time, path string, file repository.Item) buildinfo.Document {
	return buildinfo.Document{
		Name:    "app",
		Number:  number,
		Started: started,
		Modules: []buildinfo.Module{
			{
				ID: "app",
				Artifacts: []buildinfo.Artifact{
					{
						Name: file.Name,
						Path: path,
						SHA1: file.Checksums.SHA1,
					},
				},
			},
		},
	}
}

func TestPublishNeedsAnExistingProject(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, db := newService(t)

	err := builds.PublishDocument(ctx, "nope", run("1", time.Now()), "admin")
	if !errors.Is(err, buildinfo.ErrInvalid) {
		t.Errorf("publish to a missing project = %v, want ErrInvalid", err)
	}

	_, err = repos.GetRepository(ctx, builds.Repository("nope"))
	if !errors.Is(err, repository.ErrRepositoryNotFound) {
		t.Errorf("build-info repository of the missing project: %v, want none", err)
	}

	if err := db.UpsertProject(ctx, database.UpsertProjectParams{
		Key:    "acme",
		Config: []byte(`{}`),
		Now:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if err := builds.PublishDocument(ctx, "acme", run("1", time.Now()), "admin"); err != nil {
		t.Errorf("publish to an existing project = %v", err)
	}
}

func TestRepublishReplacesTheRun(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)
	started := time.Now().Truncate(time.Millisecond)

	first := deployFile(t, repos, "src", "re/a1.txt", "a1")
	second := deployFile(t, repos, "src", "re/a2.txt", "a2")

	doc := producing("1", started, "src/re/a1.txt", first)
	if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
		t.Fatal(err)
	}

	if _, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		Status: "tested",
	}, "admin", buildinfo.AllowAll); err != nil {
		t.Fatal(err)
	}

	doc.Modules[0].Artifacts = append(doc.Modules[0].Artifacts, buildinfo.Artifact{
		Name: second.Name,
		Path: "src/re/a2.txt",
		SHA1: second.Checksums.SHA1,
	})

	for range 2 {
		if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
			t.Fatal(err)
		}
	}

	runs, err := builds.Runs(ctx, "", "app")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v %v, want one", runs, err)
	}

	run, err := builds.Run(ctx, "", "app", "1")
	if err != nil {
		t.Fatal(err)
	}

	if got := len(run.Document.Modules[0].Artifacts); got != 2 {
		t.Errorf("artifacts of the republished run = %d, want 2", got)
	}

	if len(run.Statuses) != 1 || run.Statuses[0].Status != "tested" {
		t.Errorf("statuses = %+v, want the promotion of the replaced run", run.Statuses)
	}

	items, err := builds.Items(ctx, "", "app", "1", false)
	if err != nil || len(items) != 2 {
		t.Errorf("items = %+v %v, want both artifacts", items, err)
	}
}

func TestPromoteReportsEachFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		dryRun bool
		copy   bool
		want   string
	}{
		{
			name:   "dry run of a copy",
			dryRun: true,
			copy:   true,
			want:   "would copy src/p/f.txt to dst/p/f.txt",
		},
		{
			name:   "dry run of a move",
			dryRun: true,
			want:   "would move src/p/f.txt to dst/p/f.txt",
		},
		{
			name: "copy",
			copy: true,
			want: "copied src/p/f.txt to dst/p/f.txt",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			builds, repos, _ := newService(t)

			built := deployFile(t, repos, "src", "p/f.txt", "f")
			deployFile(t, repos, "dst", "keep.txt", "k")

			if err := builds.PublishDocument(
				ctx,
				"",
				producing("1", time.Now(), "src/p/f.txt", built),
				"admin",
			); err != nil {
				t.Fatal(err)
			}

			msgs, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
				TargetRepository: "dst",
				Copy:             tt.copy,
				DryRun:           tt.dryRun,
			}, "admin", buildinfo.AllowAll)
			if err != nil {
				t.Fatal(err)
			}

			if len(msgs) != 1 || msgs[0].Level != buildinfo.LevelInfo || msgs[0].Text != tt.want {
				t.Errorf("messages = %+v, want info %q", msgs, tt.want)
			}

			_, err = repos.Stat(ctx, "dst", "p/f.txt")
			if tt.dryRun != errors.Is(err, repository.ErrNotFound) {
				t.Errorf("dst/p/f.txt after the promotion: %v", err)
			}
		})
	}
}

func TestPromoteNeedsDeleteToReplaceAFile(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)

	built := deployFile(t, repos, "src", "ow/f.txt", "new")
	deployFile(t, repos, "dst", "ow/f.txt", "original")
	same := deployFile(t, repos, "src", "ow/same.txt", "same")
	deployFile(t, repos, "dst", "ow/same.txt", "same")

	doc := producing("1", time.Now(), "src/ow/f.txt", built)
	doc.Modules[0].Artifacts = append(doc.Modules[0].Artifacts, buildinfo.Artifact{
		Name: same.Name,
		Path: "src/ow/same.txt",
		SHA1: same.Checksums.SHA1,
	})

	if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
		t.Fatal(err)
	}

	msgs, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "dst",
		Copy:             true,
		Partial:          true,
	}, "dev", func(_ repository.Item, a auth.Action) bool {
		return a != auth.ActionDelete
	})
	if err != nil {
		t.Fatal(err)
	}

	warnings := slices.DeleteFunc(msgs, func(m buildinfo.Message) bool {
		return m.Level != buildinfo.LevelWarning
	})
	if len(warnings) != 1 || !strings.Contains(warnings[0].Text, "skipped src/ow/f.txt: permission denied") {
		t.Errorf("warnings = %+v, want one skipped src/ow/f.txt", warnings)
	}

	kept, err := repos.Stat(ctx, "dst", "ow/f.txt")
	if err != nil || kept.Checksums.SHA1 == built.Checksums.SHA1 {
		t.Errorf("dst/ow/f.txt = %+v %v, want the original kept", kept.Checksums, err)
	}
}

func TestPromoteChangesNothingWhenAFileIsRefused(t *testing.T) {
	t.Parallel()

	without := func(denied auth.Action, repo, name string) buildinfo.ItemCheck {
		return func(it repository.Item, a auth.Action) bool {
			return a != denied || it.Repository != repo || it.Name != name
		}
	}

	tests := []struct {
		name         string
		check        buildinfo.ItemCheck
		promotion    buildinfo.Promotion
		wantMessages []string
		wantErr      error
		wantLevel    buildinfo.Level
		wantPromoted []string
		wantStatuses int
		secondIn     string
		isRepeated   bool
	}{
		{
			name: "the source repository holds no artifact",
			promotion: buildinfo.Promotion{
				SourceRepository: "other",
			},
			check:   buildinfo.AllowAll,
			wantErr: buildinfo.ErrNoArtifactInSource,
			wantMessages: []string{
				"the source repository holds no artifact of the build: other",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "a dry run whose source repository holds no artifact",
			promotion: buildinfo.Promotion{
				SourceRepository: "other",
				DryRun:           true,
			},
			check: buildinfo.AllowAll,
			wantMessages: []string{
				"the source repository holds no artifact of the build: other",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "the source repository holds one of the artifacts",
			promotion: buildinfo.Promotion{
				SourceRepository: "src",
			},
			secondIn: "other",
			check:    buildinfo.AllowAll,
			wantMessages: []string{
				"moved src/p/a.txt to dst/p/a.txt",
			},
			wantLevel: buildinfo.LevelInfo,
			wantPromoted: []string{
				"p/a.txt",
			},
			wantStatuses: 1,
		},
		{
			name: "a repeated promotion whose artifacts are all in the target",
			promotion: buildinfo.Promotion{
				SourceRepository: "src",
			},
			isRepeated: true,
			check:      buildinfo.AllowAll,
			wantPromoted: []string{
				"p/a.txt",
				"p/b.txt",
			},
			wantStatuses: 2,
		},
		{
			name: "every permission",
			wantMessages: []string{
				"moved src/p/a.txt to dst/p/a.txt",
				"moved src/p/b.txt to dst/p/b.txt",
			},
			check:     buildinfo.AllowAll,
			wantLevel: buildinfo.LevelInfo,
			wantPromoted: []string{
				"p/a.txt",
				"p/b.txt",
			},
			wantStatuses: 1,
		},
		{
			name:    "one file may not be moved",
			check:   without(auth.ActionDelete, "src", "b.txt"),
			wantErr: repository.ErrForbidden,
			wantMessages: []string{
				"cannot promote src/p/b.txt: permission denied: moving needs delete permission",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "one file may not be moved but is copied",
			promotion: buildinfo.Promotion{
				Copy: true,
			},
			check: without(auth.ActionDelete, "src", "b.txt"),
			wantMessages: []string{
				"copied src/p/a.txt to dst/p/a.txt",
				"copied src/p/b.txt to dst/p/b.txt",
			},
			wantLevel: buildinfo.LevelInfo,
			wantPromoted: []string{
				"p/a.txt",
				"p/b.txt",
			},
			wantStatuses: 1,
		},
		{
			name:    "one file may not be read",
			check:   without(auth.ActionRead, "src", "a.txt"),
			wantErr: repository.ErrForbidden,
			wantMessages: []string{
				"cannot promote src/p/a.txt: permission denied: no read permission",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "a dry run lists the refused file",
			promotion: buildinfo.Promotion{
				DryRun: true,
			},
			check: without(auth.ActionWrite, "dst", "b.txt"),
			wantMessages: []string{
				"cannot promote src/p/b.txt: permission denied: no write permission on dst/p/b.txt",
				"would move src/p/a.txt to dst/p/a.txt",
			},
		},
		{
			name: "every file refused, all listed",
			check: func(_ repository.Item, a auth.Action) bool {
				return a != auth.ActionDelete
			},
			wantErr: repository.ErrForbidden,
			wantMessages: []string{
				"cannot promote src/p/a.txt: permission denied: moving needs delete permission",
				"cannot promote src/p/b.txt: permission denied: moving needs delete permission",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "every file refused, stopping at the first",
			promotion: buildinfo.Promotion{
				FailFast: true,
			},
			check: func(_ repository.Item, a auth.Action) bool {
				return a != auth.ActionDelete
			},
			wantErr: repository.ErrForbidden,
			wantMessages: []string{
				"cannot promote src/p/a.txt: permission denied: moving needs delete permission",
			},
			wantLevel: buildinfo.LevelError,
		},
		{
			name: "a partial promotion skips the refused file",
			promotion: buildinfo.Promotion{
				Partial: true,
			},
			check: without(auth.ActionDelete, "src", "b.txt"),
			wantMessages: []string{
				"skipped src/p/b.txt: permission denied: moving needs delete permission",
				"moved src/p/a.txt to dst/p/a.txt",
			},
			wantPromoted: []string{
				"p/a.txt",
			},
			wantStatuses: 1,
		},
		{
			name: "a partial promotion of no file records no status",
			promotion: buildinfo.Promotion{
				Partial: true,
			},
			check: func(_ repository.Item, a auth.Action) bool {
				return a != auth.ActionDelete
			},
			wantMessages: []string{
				"skipped src/p/a.txt: permission denied: moving needs delete permission",
				"skipped src/p/b.txt: permission denied: moving needs delete permission",
			},
			wantLevel: buildinfo.LevelWarning,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			builds, repos, _ := newService(t)

			first := deployFile(t, repos, "src", "p/a.txt", "a")
			secondRepository := cmp.Or(tt.secondIn, "src")
			second := deployFile(t, repos, secondRepository, "p/b.txt", "b")
			deployFile(t, repos, "other", "unrelated.txt", "u")
			deployFile(t, repos, "dst", "keep.txt", "k")

			doc := producing("1", time.Now(), "src/p/a.txt", first)
			doc.Modules[0].Artifacts = append(doc.Modules[0].Artifacts, buildinfo.Artifact{
				Name: second.Name,
				Path: secondRepository + "/p/b.txt",
				SHA1: second.Checksums.SHA1,
			})

			if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
				t.Fatal(err)
			}

			tt.promotion.TargetRepository = "dst"
			tt.promotion.Status = "released"

			if tt.isRepeated {
				if _, err := builds.Promote(ctx, "", "app", "1", tt.promotion, "dev", tt.check); err != nil {
					t.Fatal(err)
				}
			}

			msgs, err := builds.Promote(ctx, "", "app", "1", tt.promotion, "dev", tt.check)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Promote = %v, want %v", err, tt.wantErr)
			}

			texts := make([]string, 0, len(msgs))
			for _, m := range msgs {
				texts = append(texts, m.Text)

				if tt.wantLevel != "" && m.Level != tt.wantLevel {
					t.Errorf("message %+v, want level %s", m, tt.wantLevel)
				}
			}

			if !slices.Equal(texts, tt.wantMessages) {
				t.Errorf("messages = %q, want %q", texts, tt.wantMessages)
			}

			var promoted []string

			for _, path := range []string{
				"p/a.txt",
				"p/b.txt",
			} {
				if _, err := repos.Stat(ctx, "dst", path); err == nil {
					promoted = append(promoted, path)
				}
			}

			if !slices.Equal(promoted, tt.wantPromoted) {
				t.Errorf("promoted files = %v, want %v", promoted, tt.wantPromoted)
			}

			stored, err := builds.Run(ctx, "", "app", "1")
			if err != nil {
				t.Fatal(err)
			}

			if len(stored.Statuses) != tt.wantStatuses {
				t.Errorf("statuses = %+v, want %d", stored.Statuses, tt.wantStatuses)
			}
		})
	}
}

func TestTrashedArtifactsAreNotFilesOfTheBuild(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)

	deleted := deployFile(t, repos, "src", "t/deleted.txt", "deleted")
	kept := deployFile(t, repos, "src", "t/kept.txt", "kept")
	deployFile(t, repos, "dst", "keep.txt", "k")

	for number, file := range map[string]repository.Item{
		"1": deleted,
		"2": kept,
	} {
		if err := builds.PublishDocument(
			ctx,
			"",
			producing(number, time.Now(), "src/"+file.Path(), file),
			"admin",
		); err != nil {
			t.Fatal(err)
		}

		if err := repos.DeleteToTrash(ctx, "src", file.Path(), "dev"); err != nil {
			t.Fatal(err)
		}
	}

	deployFile(t, repos, "src", "t/kept.txt", "kept")

	if items, err := builds.Items(ctx, "", "app", "1", false); !errors.Is(err, buildinfo.ErrArtifactNotStored) {
		t.Errorf("Items of a deleted file = %+v %v, want ErrArtifactNotStored", items, err)
	}

	items, err := builds.Items(ctx, "", "app", "2", false)
	if err != nil || len(items) != 1 || items[0].Repository != "src" {
		t.Errorf("Items of a file uploaded again = %+v %v, want the one in src", items, err)
	}

	msgs, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "dst",
	}, "admin", buildinfo.AllowAll)
	if !errors.Is(err, repository.ErrNotFound) || len(msgs) != 1 ||
		!strings.Contains(msgs[0].Text, "src/t/deleted.txt") {
		t.Errorf("Promote a deleted file = %+v %v, want ErrNotFound naming it", msgs, err)
	}

	if err := builds.Discard(ctx, "", "app", buildinfo.Retention{
		MinStarted:      time.Now().Add(time.Hour),
		DeleteArtifacts: true,
	}, buildinfo.AllowAll); err != nil {
		t.Fatal(err)
	}

	if _, err := repos.Stat(ctx, repos.TrashRepository(), "src/t/deleted.txt"); err != nil {
		t.Errorf("the trash entry after the promotion and the discard: %v, want it kept", err)
	}
}

func TestDiscardDeletesOnlyTheRecordedArtifacts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		recordedPath string
		removeFirst  bool
	}{
		{
			name:         "path with the repository",
			recordedPath: "z-src/del/x.bin",
		},
		{
			name:         "path inside the repository",
			recordedPath: "del/x.bin",
		},
		{
			name:         "recorded file already gone",
			recordedPath: "z-src/del/x.bin",
			removeFirst:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			builds, repos, _ := newService(t)
			now := time.Now()

			deployFile(t, repos, "a-other", "other/innocent.bin", "shared content")
			built := deployFile(t, repos, "z-src", "del/x.bin", "shared content")
			next := deployFile(t, repos, "z-src", "del/y.bin", "run 2")

			for _, doc := range []buildinfo.Document{
				producing("1", now.Add(-time.Hour), tt.recordedPath, built),
				producing("2", now, "z-src/del/y.bin", next),
			} {
				if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
					t.Fatal(err)
				}
			}

			if tt.removeFirst {
				if err := repos.Delete(ctx, "z-src", "del/x.bin"); err != nil {
					t.Fatal(err)
				}
			}

			err := builds.Discard(ctx, "", "app", buildinfo.Retention{
				MaxRuns:         1,
				DeleteArtifacts: true,
			}, buildinfo.AllowAll)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := repos.Stat(ctx, "a-other", "other/innocent.bin"); err != nil {
				t.Errorf("unrelated file with the same content: %v, want it kept", err)
			}

			if _, err := repos.Stat(ctx, "z-src", "del/x.bin"); !errors.Is(err, repository.ErrNotFound) {
				t.Errorf("artifact of the discarded run: %v, want it deleted", err)
			}

			if _, err := repos.Stat(ctx, "z-src", "del/y.bin"); err != nil {
				t.Errorf("artifact of the kept run: %v", err)
			}
		})
	}
}

func TestDiscardKeepsFilesOfAnotherRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		discardedNumber string
		path            string
		props           repository.Properties
	}{
		{
			name:            "same build, another number, elsewhere",
			discardedNumber: "1",
			path:            "del/x2.bin",
			props: repository.Properties{
				"build.name": {
					"app",
				},
				"build.number": {
					"2",
				},
			},
		},
		{
			name:            "same build, another number, at the recorded path",
			discardedNumber: "1",
			path:            "del/x.bin",
			props: repository.Properties{
				"build.name": {
					"app",
				},
				"build.number": {
					"2",
				},
			},
		},
		{
			name:            "another build at the recorded path",
			discardedNumber: "1",
			path:            "del/x.bin",
			props: repository.Properties{
				"build.name": {
					"other",
				},
				"build.number": {
					"1",
				},
			},
		},
		{
			name:            "same build, another number, untagged at the recorded path",
			discardedNumber: "1",
			path:            "del/x.bin",
		},
		{
			name:            "same build and number, another start time",
			discardedNumber: "2",
			path:            "del/x2.bin",
			props: repository.Properties{
				"build.name": {
					"app",
				},
				"build.number": {
					"2",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			builds, repos, _ := newService(t)
			now := time.Now()

			gone := deployFile(t, repos, "z-src", "del/x.bin", "shared content")
			if err := repos.Delete(ctx, "z-src", "del/x.bin"); err != nil {
				t.Fatal(err)
			}

			kept := deployTagged(t, repos, "z-src", tt.path, "shared content", tt.props)

			own := deployTagged(t, repos, "z-src", "del/own.bin", "discarded content", repository.Properties{
				"build.name": {
					"app",
				},
				"build.number": {
					tt.discardedNumber,
				},
			})

			discarded := producing(tt.discardedNumber, now.Add(-time.Hour), "z-src/del/x.bin", gone)
			discarded.Modules = append(
				discarded.Modules,
				producing(tt.discardedNumber, now, "z-src/del/own.bin", own).Modules...,
			)

			for _, doc := range []buildinfo.Document{
				discarded,
				producing("2", now, "z-src/"+tt.path, kept),
			} {
				if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
					t.Fatal(err)
				}
			}

			err := builds.Discard(ctx, "", "app", buildinfo.Retention{
				MaxRuns:         1,
				DeleteArtifacts: true,
			}, buildinfo.AllowAll)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := repos.Stat(ctx, "z-src", tt.path); err != nil {
				t.Errorf("file of another run: %v, want it kept", err)
			}

			if _, err := repos.Stat(ctx, "z-src", "del/own.bin"); !errors.Is(err, repository.ErrNotFound) {
				t.Errorf("file only the discarded run recorded: %v, want ErrNotFound", err)
			}
		})
	}
}

func TestBuildItemsLeaveOutReleaseCopies(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)
	now := time.Now()
	tags := repository.Properties{
		"build.name": {
			"app",
		},
		"build.number": {
			"1",
		},
	}

	if err := repos.CreateRepository(ctx, repository.Repository{
		Name:   "releases",
		Class:  repository.ClassLocal,
		Format: repository.FormatRelease,
	}); err != nil {
		t.Fatal(err)
	}

	built := deployTagged(t, repos, "src", "app/f.jar", "jar", tags)
	deployTagged(t, repos, "releases", "rel/1/artifacts/app/f.jar", "jar", tags)
	deployFile(t, repos, "dst", "keep.txt", "k")
	next := deployFile(t, repos, "src", "app/g.jar", "run 2")

	for _, doc := range []buildinfo.Document{
		producing("1", now.Add(-time.Hour), "src/app/f.jar", built),
		producing("2", now, "src/app/g.jar", next),
	} {
		if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
			t.Fatal(err)
		}
	}

	items, err := builds.Items(ctx, "", "app", "1", false)
	if err != nil {
		t.Fatal(err)
	}

	if len(items) != 1 || items[0].Repository != "src" {
		t.Errorf("items = %+v, want only src/app/f.jar", items)
	}

	if _, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "dst",
	}, "admin", buildinfo.AllowAll); err != nil {
		t.Fatal(err)
	}

	if _, err := repos.Stat(ctx, "releases", "rel/1/artifacts/app/f.jar"); err != nil {
		t.Errorf("release copy after the promotion: %v, want it in place", err)
	}

	if err := builds.Discard(ctx, "", "app", buildinfo.Retention{
		MaxRuns:         1,
		DeleteArtifacts: true,
	}, buildinfo.AllowAll); err != nil {
		t.Fatal(err)
	}

	if _, err := repos.Stat(ctx, "releases", "rel/1/artifacts/app/f.jar"); err != nil {
		t.Errorf("release copy after the discard: %v, want it kept", err)
	}

	if _, err := repos.Stat(ctx, "dst", "app/f.jar"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("promoted artifact of the discarded run: %v, want it deleted", err)
	}
}

func TestPublishKeepsBuildsOutOfAnotherProjectsRepository(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, db := newService(t)
	projects := project.New(db)

	for _, key := range []string{
		"alpha",
		"beta",
	} {
		if _, err := projects.Put(ctx, project.Project{
			Key:  key,
			Name: key,
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := repos.CreateRepository(ctx, repository.Repository{
		Name:    builds.Repository("beta"),
		Class:   repository.ClassLocal,
		Format:  repository.FormatBuild,
		Project: "alpha",
	}); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		project string
	}{
		{
			name:    "repository of another project",
			project: "beta",
		},
		{
			name:    "project that does not exist",
			project: "gamma",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := builds.PublishDocument(ctx, tt.project, run("1", time.Now()), "admin")
			if !errors.Is(err, buildinfo.ErrInvalid) {
				t.Fatalf("PublishDocument = %v; want ErrInvalid", err)
			}

			if _, err := repos.Stat(ctx, builds.Repository(tt.project), "app/1.json"); err == nil {
				t.Error("the build-info file was stored")
			}
		})
	}
}

func TestPromoteNeedsDeletePermissionToOverwrite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)

	for _, name := range []string{
		"libs",
		"prod",
	} {
		if err := repos.CreateRepository(ctx, repository.Repository{
			Name:   name,
			Class:  repository.ClassLocal,
			Format: repository.FormatGeneric,
		}); err != nil {
			t.Fatal(err)
		}
	}

	deploy := func(repo, body string) repository.Item {
		item, err := repos.Deploy(ctx, repository.DeployInput{
			Repository: repo,
			Path:       "app.bin",
			Body:       strings.NewReader(body),
		})
		if err != nil {
			t.Fatal(err)
		}

		return item
	}
	built := deploy("libs", "built")
	original := deploy("prod", "original")

	doc := run("1", time.Now())

	doc.Modules[0].Artifacts = []buildinfo.Artifact{
		{
			Name: "app.bin",
			SHA1: built.Checksums.SHA1,
		},
	}
	if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		canDelete bool
		wantError bool
		wantSHA   string
	}{
		{
			name:      "without delete permission",
			wantError: true,
			wantSHA:   original.Checksums.SHA256,
		},
		{
			name:      "with delete permission",
			canDelete: true,
			wantSHA:   built.Checksums.SHA256,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
				TargetRepository: "prod",
				Copy:             true,
				Partial:          true,
			}, "dev", func(_ repository.Item, a auth.Action) bool {
				return a != auth.ActionDelete || tt.canDelete
			})
			if err != nil {
				t.Fatal(err)
			}

			skipped := slices.ContainsFunc(msgs, func(m buildinfo.Message) bool {
				return m.Level == buildinfo.LevelWarning && strings.HasPrefix(m.Text, "skipped libs/app.bin")
			})
			if skipped != tt.wantError {
				t.Errorf("Promote reported %+v; want libs/app.bin skipped %t", msgs, tt.wantError)
			}

			got, err := repos.Stat(ctx, "prod", "app.bin")
			if err != nil {
				t.Fatal(err)
			}

			if got.Checksums.SHA256 != tt.wantSHA {
				t.Errorf("prod/app.bin has SHA-256 %s; want %s", got.Checksums.SHA256, tt.wantSHA)
			}
		})
	}
}

func TestPromoteRefusesBlockedFiles(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	builds, repos, _ := newService(t)

	for _, name := range []string{
		"libs",
		"prod",
	} {
		if err := repos.CreateRepository(ctx, repository.Repository{
			Name:   name,
			Class:  repository.ClassLocal,
			Format: "generic",
		}); err != nil {
			t.Fatal(err)
		}
	}

	artifacts := make([]buildinfo.Artifact, 0, 2)

	for _, name := range []string{
		"app.bin",
		"blocked.bin",
	} {
		item, err := repos.Deploy(ctx, repository.DeployInput{
			Repository: "libs",
			Path:       name,
			Body:       strings.NewReader("content of " + name),
			User:       "admin",
		})
		if err != nil {
			t.Fatal(err)
		}

		artifacts = append(artifacts, buildinfo.Artifact{
			Name: name,
			SHA1: item.Checksums.SHA1,
		})
	}

	doc := run("1", time.Now())
	doc.Modules[0].Artifacts = artifacts

	if err := builds.PublishDocument(ctx, "", doc, "admin"); err != nil {
		t.Fatal(err)
	}

	builds.SetDownloadBlocker(func(_ context.Context, file repository.Item) error {
		if file.Name == "blocked.bin" {
			return fmt.Errorf("%w: %s is blocked", repository.ErrForbidden, file.Name)
		}

		return nil
	})

	if _, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "prod",
		Copy:             true,
	}, "admin", buildinfo.AllowAll); !errors.Is(err, repository.ErrForbidden) {
		t.Errorf("Promote with a blocked file = %v; want ErrForbidden", err)
	}

	if _, err := repos.Stat(ctx, "prod", "app.bin"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("Stat of the other file after a refused promotion = %v; want ErrNotFound", err)
	}

	msgs, err := builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "prod",
		Copy:             true,
		Partial:          true,
	}, "admin", buildinfo.AllowAll)
	if err != nil {
		t.Fatal(err)
	}

	errs := slices.DeleteFunc(slices.Clone(msgs), func(m buildinfo.Message) bool {
		return m.Level != buildinfo.LevelError
	})
	if len(errs) != 1 || !strings.Contains(errs[0].Text, "blocked.bin") {
		t.Errorf("Promote report = %+v; want one error, for blocked.bin", msgs)
	}

	if _, err := repos.Stat(ctx, "prod", "blocked.bin"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("Stat of the promoted blocked file = %v; want ErrNotFound", err)
	}

	if _, err := repos.Stat(ctx, "prod", "app.bin"); err != nil {
		t.Errorf("Stat of the promoted file = %v", err)
	}

	_, err = builds.Promote(ctx, "", "app", "1", buildinfo.Promotion{
		TargetRepository: "prod",
		FailFast:         true,
	}, "admin", buildinfo.AllowAll)
	if !errors.Is(err, repository.ErrForbidden) {
		t.Errorf("Promote with fail fast = %v; want ErrForbidden", err)
	}

	if _, err := repos.Stat(ctx, "libs", "blocked.bin"); err != nil {
		t.Errorf("Stat of the blocked file after a refused move = %v", err)
	}
}
