//go:build integration

package xray

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"relic/internal/access/auth"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
	"relic/internal/scanning/scan"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

func TestReadableInReportsARepositoryLookupFailure(t *testing.T) {
	t.Parallel()

	db := databasetest.NewDB(t)
	h := &Handler{
		repos: repository.NewService(db, objectstoretest.NewMemory(), slog.New(slog.DiscardHandler)),
		Permissions: func(context.Context) (auth.Permissions, error) {
			return auth.Permissions{}, nil
		},
	}
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{
		Username: "alice",
	})

	if _, err := h.readableIn(ctx, "no-such-repository"); err != nil {
		t.Errorf("readableIn of an unknown repository = %v, want nothing readable and no error", err)
	}

	db.Close()

	if _, err := h.readableIn(ctx, "libs"); err == nil {
		t.Error("readableIn with the database gone answered as if the repository were unreadable")
	}
}

func TestGraphScansTheJobQueueRefusesAreFailed(t *testing.T) {
	t.Parallel()

	db := databasetest.NewDB(t)
	log := slog.New(slog.DiscardHandler)
	results := scan.NewResults(db)

	var refused uuid.UUID

	h := New(
		nil,
		results,
		nil,
		scan.NewService(db, objectstoretest.NewMemory(), nil, nil, scan.DefaultLimits, log),
		nil,
		func(_ context.Context, id uuid.UUID) error {
			refused = id

			return errors.New("the job queue refused it")
		},
		func(context.Context) (bool, error) {
			return true, nil
		},
		log,
	)

	rec := httptest.NewRecorder()
	h.postGraph(rec, httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/xray/api/v1/scan/graph",
		strings.NewReader(`{"component_id":"root","nodes":[{"component_id":"npm://lodash:4.17.15"}]}`),
	))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("a graph scan the job queue refuses = %d %s, want 500", rec.Code, rec.Body)
	}

	if g, err := results.GraphScan(t.Context(), refused); err != nil || g.Status != scan.StatusFailed {
		t.Errorf("the refused scan = %+v, %v; want it failed", g, err)
	}
}
