//go:build integration

package repository

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // wire checksum
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func countingUpstream(t *testing.T, handle func(w http.ResponseWriter, n int32)) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		handle(w, hits.Add(1))
	}))
	t.Cleanup(srv.Close)

	return srv, &hits
}

func TestRemoteMissedRetrievals(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	srv, hits := countingUpstream(t, func(w http.ResponseWriter, _ int32) {
		w.WriteHeader(http.StatusNotFound)
	})

	off := int64(0)

	createRepo(t, s, remoteRepo("absent-remote", RemoteConfig{
		URL: srv.URL,
	}))
	createRepo(t, s, remoteRepo("absent-off-remote", RemoteConfig{
		URL:                               srv.URL,
		MissedRetrievalCachePeriodSeconds: &off,
	}))

	now := time.Now()
	s.now = func() time.Time {
		return now
	}

	for range 3 {
		if _, err := s.Resolve(t.Context(), "absent-remote", "a/missing.jar"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("resolve = %v", err)
		}
	}

	if n := hits.Load(); n != 1 {
		t.Errorf("upstream asked %d times for a missing file, want once in the missed-retrieval period", n)
	}

	now = now.Add(31 * time.Minute)

	if _, err := s.Resolve(
		t.Context(),
		"absent-remote",
		"a/missing.jar",
	); !errors.Is(err, ErrNotFound) ||
		hits.Load() != 2 {
		t.Errorf("after the period, resolve = %v with %d upstream requests, want a second request", err, hits.Load())
	}

	hits.Store(0)

	for range 2 {
		_, _ = s.Resolve(t.Context(), "absent-off-remote", "a/missing.jar")
	}

	if n := hits.Load(); n != 2 {
		t.Errorf("with the period off, upstream asked %d times, want every time", n)
	}
}

func metadataFile(upstream string) UpstreamFile {
	return UpstreamFile{
		URL:      upstream + "/index",
		Path:     "index",
		Metadata: true,
	}
}

func TestResolveUpstreamAsksAgainAfterTheCachePeriod(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	s.RegisterMetadata(func(name string) bool {
		return name == "index.json"
	})

	srv, hits := countingUpstream(t, func(w http.ResponseWriter, n int32) {
		_, _ = fmt.Fprintf(w, "answer %d", n)
	})
	r := remoteRepo("go-remote", RemoteConfig{
		URL: srv.URL,
	})
	createRepo(t, s, r)

	now := time.Now()
	s.now = func() time.Time {
		return now
	}

	for _, tt := range []struct {
		name     string
		after    time.Duration
		path     string
		metadata bool
		maxAge   time.Duration
		want     int32
	}{
		{
			name:     "first request",
			metadata: true,
			want:     1,
		},
		{
			name:     "within the period",
			after:    time.Hour,
			metadata: true,
			want:     1,
		},
		{
			name:  "after the period, a file that is not metadata",
			after: 2 * time.Hour,
			want:  1,
		},
		{
			name:     "after the period",
			metadata: true,
			want:     2,
		},
		{
			name: "a file that is metadata by name",
			path: "lib/index.json",
			want: 3,
		},
		{
			name:  "the same file after the period, with a trailing slash",
			after: 3 * time.Hour,
			path:  "lib/index.json/",
			want:  4,
		},
		{
			name:   "within the period, with a shorter maximum age",
			after:  2 * time.Minute,
			path:   "lib/index.json",
			maxAge: time.Minute,
			want:   5,
		},
	} {
		now = now.Add(tt.after)

		path := cmp.Or(tt.path, "lookup/lib@v1.0.0")
		if _, err := s.ResolveUpstream(t.Context(), r, UpstreamFile{
			URL:      srv.URL + "/" + path,
			Path:     path,
			Metadata: tt.metadata,
			MaxAge:   tt.maxAge,
		}); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}

		if n := hits.Load(); n != tt.want {
			t.Errorf("%s: upstream asked %d times, want %d", tt.name, n, tt.want)
		}
	}
}

func TestFailedRefreshIsNotRepeatedAtOnce(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	var down atomic.Bool

	srv, hits := countingUpstream(t, func(w http.ResponseWriter, n int32) {
		if down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		_, _ = fmt.Fprintf(w, "answer %d", n)
	})
	r := remoteRepo("go-remote", RemoteConfig{
		URL: srv.URL,
	})
	createRepo(t, s, r)

	now := time.Now()
	s.now = func() time.Time {
		return now
	}

	for _, tt := range []struct {
		name  string
		after time.Duration
		down  bool
		want  string
		hits  int32
	}{
		{
			name: "first request",
			want: "answer 1",
			hits: 1,
		},
		{
			name:  "the refresh fails",
			after: 3 * time.Hour,
			down:  true,
			want:  "answer 1",
			hits:  2,
		},
		{
			name:  "right after the failure",
			after: time.Second,
			down:  true,
			want:  "answer 1",
			hits:  2,
		},
		{
			name:  "a minute later, with the upstream back",
			after: time.Minute,
			want:  "answer 3",
			hits:  3,
		},
	} {
		now = now.Add(tt.after)

		down.Store(tt.down)

		item, err := s.ResolveUpstream(t.Context(), r, metadataFile(srv.URL))
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}

		if item.Checksums.SHA256 != sha256Hex(tt.want) || hits.Load() != tt.hits {
			t.Errorf("%s: upstream asked %d times, want %d and %q", tt.name, hits.Load(), tt.hits, tt.want)
		}
	}
}

func TestFailedRefreshIsRememberedWhenTheClientGivesUp(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	srv, hits := countingUpstream(t, func(w http.ResponseWriter, n int32) {
		if n > 1 {
			time.Sleep(300 * time.Millisecond)
			return
		}

		_, _ = io.WriteString(w, "first")
	})
	r := remoteRepo("go-remote", RemoteConfig{
		URL:                 srv.URL,
		TimeoutMilliseconds: 100,
	})
	createRepo(t, s, r)

	if _, err := s.ResolveUpstream(t.Context(), r, metadataFile(srv.URL)); err != nil {
		t.Fatal(err)
	}

	s.now = func() time.Time {
		return time.Now().Add(3 * time.Hour)
	}

	impatient, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	if _, err := s.ResolveUpstream(impatient, r, metadataFile(srv.URL)); err != nil {
		t.Fatal(err)
	}

	for !s.failedRefresh.recent("go-remote\x00index", s.now()) {
		select {
		case <-t.Context().Done():
			t.Fatal("the failed refresh was not remembered")
		case <-time.After(10 * time.Millisecond):
		}
	}

	asked := hits.Load()

	item, err := s.ResolveUpstream(t.Context(), r, metadataFile(srv.URL))
	if err != nil || item.Checksums.SHA256 != sha256Hex("first") {
		t.Fatalf("after the failure = %+v, %v; want the cached file", item.Checksums, err)
	}

	if n := hits.Load(); n != asked {
		t.Errorf("upstream asked %d more times", n-asked)
	}
}

func TestResolveUpstreamReplacesAFileWithAnotherChecksum(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	var content atomic.Value

	content.Store("first")

	srv, hits := countingUpstream(t, func(w http.ResponseWriter, _ int32) {
		_, _ = io.WriteString(w, content.Load().(string))
	})
	r := remoteRepo("archives", RemoteConfig{
		URL: srv.URL,
	})
	createRepo(t, s, r)

	for _, tt := range []struct {
		name, serves, expects string
		hits                  int32
		err                   error
	}{
		{
			name:    "a body that is not the file",
			serves:  "login page",
			expects: "first",
			hits:    1,
			err:     ErrUpstream,
		},
		{
			name:    "the file",
			serves:  "first",
			expects: "first",
			hits:    2,
		},
		{
			name:    "the cached file",
			serves:  "second",
			expects: "first",
			hits:    2,
		},
		{
			name:    "its replacement",
			serves:  "second",
			expects: "second",
			hits:    3,
		},
	} {
		content.Store(tt.serves)

		item, err := s.ResolveUpstream(t.Context(), r, UpstreamFile{
			URL:    srv.URL + "/archive.zip",
			Path:   "archive.zip",
			SHA256: sha256Hex(tt.expects),
		})
		if !errors.Is(err, tt.err) {
			t.Fatalf("%s: %v, want %v", tt.name, err, tt.err)
		}

		if err == nil && item.Checksums.SHA256 != sha256Hex(tt.expects) || hits.Load() != tt.hits {
			t.Errorf(
				"%s: %+v after %d requests, want %q after %d",
				tt.name,
				item.Checksums,
				hits.Load(),
				tt.expects,
				tt.hits,
			)
		}
	}
}

func TestRemoteUpstreamFailuresAreNotRemembered(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	srv, hits := countingUpstream(t, func(w http.ResponseWriter, n int32) {
		switch {
		case n == 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case n <= 6:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = io.WriteString(w, "content")
		}
	})
	createRepo(t, s, remoteRepo("flaky-remote", RemoteConfig{
		URL:                 srv.URL,
		TimeoutMilliseconds: 5000,
	}))

	start := time.Now()

	if _, err := s.Resolve(t.Context(), "flaky-remote", "f.bin"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("resolve through a failing upstream = %v, want ErrUpstream", err)
	}

	if hits.Load() != 3 || time.Since(start) < time.Second {
		t.Errorf("%d attempts in %s, want 3 that waited the Retry-After second", hits.Load(), time.Since(start))
	}

	if _, err := s.Resolve(t.Context(), "flaky-remote", "f.bin"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("second resolve = %v", err)
	}

	it, err := s.Resolve(t.Context(), "flaky-remote", "f.bin")
	if err != nil || readItem(t, s, it) != "content" {
		t.Errorf("once the upstream recovers, resolve = %v, %v; a failure must not be remembered", it, err)
	}
}

func TestRemoteFormatChecksums(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	var body atomic.Value

	body.Store("tampered")

	srv, _ := countingUpstream(t, func(w http.ResponseWriter, _ int32) {
		_, _ = io.WriteString(w, body.Load().(string))
	})

	r := remoteRepo("published-remote", RemoteConfig{
		URL: srv.URL,
	})
	r.Format = FormatGeneric
	createRepo(t, s, r)

	sum := sha1.Sum([]byte("genuine")) //nolint:gosec // wire checksum

	s.SetUpstreamCheck(FormatGeneric, func(context.Context, Repository, string, string, Checksums) (Checksums, error) {
		return Checksums{
			SHA1: hex.EncodeToString(sum[:]),
		}, nil
	})

	_, err := s.Resolve(t.Context(), "published-remote", "lib.jar")
	if !errors.Is(err, ErrUpstream) {
		t.Fatalf("content that does not match the published checksum = %v, want ErrUpstream", err)
	}

	if strings.Contains(err.Error(), "client") {
		t.Errorf("the upstream's checksum mismatch blames a client: %v", err)
	}

	if _, err := s.Stat(t.Context(), "published-remote", "lib.jar"); !errors.Is(err, ErrNotFound) {
		t.Errorf("mismatched content was stored: %v", err)
	}

	body.Store("genuine")

	if it, err := s.Resolve(t.Context(), "published-remote", "lib.jar"); err != nil || readItem(t, s, it) != "genuine" {
		t.Errorf("matching content = %v, %v", it, err)
	}
}

func itemContent(ctx context.Context, s *Service, it Item) (string, error) {
	rc, err := s.Open(ctx, it, nil)
	if err != nil {
		return "", err
	}

	defer func() {
		_ = rc.Close()
	}()

	b, err := io.ReadAll(rc)

	return string(b), err
}

func TestRemoteFetchCoalescedAcrossReplicas(t *testing.T) {
	t.Parallel()

	first, blobs, db := newTestService(t)
	second := NewService(db, blobs, slog.New(slog.DiscardHandler))
	second.AllowPrivateUpstreams(true)

	release := make(chan struct{})
	srv, hits := countingUpstream(t, func(w http.ResponseWriter, _ int32) {
		<-release

		_, _ = io.WriteString(w, "shared")
	})
	createRepo(t, first, remoteRepo("replicated-remote", RemoteConfig{
		URL:                 srv.URL,
		TimeoutMilliseconds: 5000,
	}))

	const each = 10

	errs := make(chan error, 2*each)
	for _, s := range []*Service{
		first,
		second,
	} {
		for range each {
			go func() {
				it, err := s.Resolve(t.Context(), "replicated-remote", "big.tar")
				if err == nil {
					var content string

					content, err = itemContent(t.Context(), s, it)
					if err == nil && content != "shared" {
						err = errors.New("wrong content")
					}
				}

				errs <- err
			}()
		}
	}

	time.Sleep(300 * time.Millisecond)
	close(release)

	for range 2 * each {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	if n := hits.Load(); n != 1 {
		t.Errorf("two replicas made %d upstream requests, want 1", n)
	}
}
