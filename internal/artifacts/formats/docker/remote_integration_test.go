//go:build integration

package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestLinkBlobReadsEachManifestOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)
	blobs := objectstoretest.NewFaulty(objectstoretest.NewMemory())
	repos := repository.NewService(databasetest.NewDB(t), blobs, log)
	svc := NewService(repos, blobs, log)

	if err := repos.CreateRepository(
		ctx,
		repository.Repository{
			Name:   "docker-local",
			Class:  repository.ClassLocal,
			Format: Format,
		},
	); err != nil {
		t.Fatal(err)
	}

	push := func(content string) string {
		sum := sha256.Sum256([]byte(content))
		digest := hex.EncodeToString(sum[:])

		if _, err := svc.FinishUpload(ctx, "docker-local", "app", "upload-"+digest[:8], 0,
			strings.NewReader(content), int64(len(content)), digest, "admin"); err != nil {
			t.Fatalf("push %q: %v", content, err)
		}

		return digest
	}

	config := `{"architecture":"amd64","os":"linux"}`
	configDigest := push(config)
	first := push("the first layer")
	second := push("the second layer")

	manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%d},`+
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:%s","size":%d},`+
		`{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:%s","size":%d}]}`,
		configDigest, len(config), first, len("the first layer"), second, len("the second layer"))
	if _, err := svc.PutManifest(ctx, PushInput{
		Repository:  "docker-local",
		Image:       "app",
		Reference:   "1.0",
		ContentType: "application/vnd.oci.image.manifest.v1+json",
		Manifest:    []byte(manifest),
		User:        "admin",
	}); err != nil {
		t.Fatal(err)
	}

	before := blobs.Calls(objectstoretest.OpGet)

	svc.linkBlob(ctx, "docker-local", "app", first)

	if reads := blobs.Calls(objectstoretest.OpGet) - before; reads != 1 {
		t.Errorf("linking the first blob read %d objects, want the manifest alone", reads)
	}

	before = blobs.Calls(objectstoretest.OpGet)

	svc.linkBlob(ctx, "docker-local", "app", second)

	if reads := blobs.Calls(objectstoretest.OpGet) - before; reads != 0 {
		t.Errorf("linking a second blob read %d objects, want the manifest's blobs remembered", reads)
	}
}

func assertSameManifest(t *testing.T, got, want Manifest) {
	t.Helper()

	if got.Digest != want.Digest || got.MediaType != want.MediaType || got.Item.Path() != want.Item.Path() {
		t.Errorf("manifest = %s %s at %s, want the cached %s %s at %s",
			got.Digest, got.MediaType, got.Item.Path(), want.Digest, want.MediaType, want.Item.Path())
	}
}

func TestManifestIsServedStaleWithoutAskingAFailingUpstreamAgain(t *testing.T) {
	t.Parallel()

	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":2,` +
		`"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},"layers":[]}`

	var requests atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = io.WriteString(w, manifest)
	}))
	t.Cleanup(upstream.Close)

	log := slog.New(slog.DiscardHandler)
	db := databasetest.NewDB(t)
	blobs := objectstoretest.NewMemory()
	repos := repository.NewService(db, blobs, log)
	repos.AllowPrivateUpstreams(true)

	s := NewService(repos, blobs, log)
	r := repository.Repository{
		Name:   "docker-remote",
		Class:  repository.ClassRemote,
		Format: repository.FormatDocker,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: upstream.URL,
			},
		},
	}

	if err := repos.CreateRepository(t.Context(), r); err != nil {
		t.Fatal(err)
	}

	cached, err := s.Manifest(t.Context(), r, "acme/app", "latest")
	if err != nil {
		t.Fatal(err)
	}

	databasetest.AgeItems(t, db, 3*time.Hour)

	for range 3 {
		stale, err := s.Manifest(t.Context(), r, "acme/app", "latest")
		if err != nil {
			t.Fatal(err)
		}

		assertSameManifest(t, stale, cached)
	}

	if n := requests.Load(); n != 2 {
		t.Errorf("the upstream got %d requests, want 2", n)
	}
}

func TestStalledManifestEndsWithTheCachedOne(t *testing.T) {
	t.Parallel()

	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":2,` +
		`"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},"layers":[]}`

	var stalls atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")

		if stalls.Load() {
			_, _ = io.WriteString(w, manifest[:10])
			_ = http.NewResponseController(w).Flush()

			<-r.Context().Done()

			return
		}

		_, _ = io.WriteString(w, manifest)
	}))
	t.Cleanup(upstream.Close)

	log := slog.New(slog.DiscardHandler)
	db := databasetest.NewDB(t)
	blobs := objectstoretest.NewMemory()
	repos := repository.NewService(db, blobs, log)
	repos.AllowPrivateUpstreams(true)

	s := NewService(repos, blobs, log)
	r := repository.Repository{
		Name:   "docker-remote",
		Class:  repository.ClassRemote,
		Format: repository.FormatDocker,
		Config: repository.Config{
			Remote: &repository.RemoteConfig{
				URL: upstream.URL,
			},
		},
	}

	if err := repos.CreateRepository(t.Context(), r); err != nil {
		t.Fatal(err)
	}

	cached, err := s.Manifest(t.Context(), r, "acme/app", "latest")
	if err != nil {
		t.Fatal(err)
	}

	databasetest.AgeItems(t, db, 3*time.Hour)
	stalls.Store(true)

	s.documentTimeout = 200 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	stale, err := s.Manifest(ctx, r, "acme/app", "latest")
	if err != nil || ctx.Err() != nil {
		t.Fatalf("a pull of a stalled tag = %v (%v), want the cached manifest", err, ctx.Err())
	}

	assertSameManifest(t, stale, cached)
}

func TestBusyRegistryIsLeftAloneAfterThreeTags(t *testing.T) {
	t.Parallel()

	const manifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":2,` +
		`"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},"layers":[]}`

	for name, tt := range map[string]struct {
		tokens, stalls bool
	}{
		"the registry": {},
		"its token server": {
			tokens: true,
		},
		"its token server, after the headers": {
			tokens: true,
			stalls: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				busy     atomic.Bool
				requests atomic.Int32
				upstream *httptest.Server
			)

			upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if busy.Load() && tt.tokens && r.URL.Path != "/token" {
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+upstream.URL+`/token"`)
					w.WriteHeader(http.StatusUnauthorized)

					return
				}

				if busy.Load() {
					requests.Add(1)

					if tt.stalls {
						w.WriteHeader(http.StatusOK)
						_ = http.NewResponseController(w).Flush()

						<-r.Context().Done()

						return
					}

					w.WriteHeader(http.StatusTooManyRequests)

					return
				}

				w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
				_, _ = io.WriteString(w, manifest)
			}))
			t.Cleanup(upstream.Close)

			log := slog.New(slog.DiscardHandler)
			db := databasetest.NewDB(t)
			blobs := objectstoretest.NewMemory()
			repos := repository.NewService(db, blobs, log)
			repos.AllowPrivateUpstreams(true)

			s := NewService(repos, blobs, log)
			r := repository.Repository{
				Name:   "docker-remote",
				Class:  repository.ClassRemote,
				Format: repository.FormatDocker,
				Config: repository.Config{
					Remote: &repository.RemoteConfig{
						URL: upstream.URL,
					},
				},
			}

			if err := repos.CreateRepository(t.Context(), r); err != nil {
				t.Fatal(err)
			}

			pull := func() {
				t.Helper()

				for tag := range 6 {
					if _, err := s.Manifest(t.Context(), r, "acme/app", fmt.Sprintf("1.%d", tag)); err != nil {
						t.Fatal(err)
					}
				}
			}

			pull()
			databasetest.AgeItems(t, db, 3*time.Hour)
			busy.Store(true)

			if tt.stalls {
				s.documentTimeout = time.Second
			}

			pull()

			if n := requests.Load(); n != 3 {
				t.Errorf("the busy registry got %d requests, want 3", n)
			}
		})
	}
}
