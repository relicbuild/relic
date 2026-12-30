package debian

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"relic/internal/access/auth"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/objectstore"
)

const (
	byHashFolder = "/by-hash/SHA256/"

	keptListsPrefix = objectstore.TemporaryKeyPrefix + "debian-lists/"

	// keptListRewrite is how old a stored list of a Release in use gets before it is stored again. A list that a new
	// Release replaces stays for the rest of objectstore.TemporaryTTL.
	keptListRewrite = objectstore.TemporaryTTL / 2

	maxKeptListTimes = 10000
)

var sha256Hex = regexp.MustCompile("^[0-9a-f]{64}$")

// IsByHash reports whether file, a path below dists/<dist>/, is a by-hash address.
func IsByHash(file string) bool { return strings.Contains(file, "/by-hash/") }

// keptLists stores the package lists of served Release files, so that a client holding an earlier Release still gets
// the lists it names. A list is stored once, compressed, however many views of a distribution have it; a view names its
// lists by the SHA-256 of their compressed and plain form.
type keptLists struct {
	blobs objectstore.Store
	now   func() time.Time

	mu     sync.Mutex
	stored map[string]time.Time
}

func (k *keptLists) keep(ctx context.Context, view, plainHash, gzipHash string, compressed []byte) error {
	if err := k.put(ctx, listKey(gzipHash), compressed); err != nil {
		return err
	}

	for _, hash := range []string{
		plainHash,
		gzipHash,
	} {
		if err := k.put(ctx, viewKey(view, hash), []byte(gzipHash)); err != nil {
			return err
		}
	}

	return nil
}

func (k *keptLists) put(ctx context.Context, key string, body []byte) error {
	if k.storedRecently(key) {
		return nil
	}

	if err := k.blobs.Put(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		return fmt.Errorf("store package list: %w", err)
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	if k.stored == nil || len(k.stored) >= maxKeptListTimes {
		k.stored = map[string]time.Time{}
	}

	k.stored[key] = k.now()

	return nil
}

func (k *keptLists) storedRecently(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()

	at, found := k.stored[key]

	return found && k.now().Sub(at) < keptListRewrite
}

// list returns the list of view with the given SHA-256, or repository.ErrNotFound.
func (k *keptLists) list(ctx context.Context, view, hash string) ([]byte, error) {
	gzipHash, err := k.get(ctx, viewKey(view, hash))
	if err != nil {
		return nil, err
	}

	compressed, err := k.get(ctx, listKey(string(gzipHash)))
	if err != nil || hash == string(gzipHash) {
		return compressed, err
	}

	return ReadIndex("Packages.gz", bytes.NewReader(compressed))
}

func (k *keptLists) get(ctx context.Context, key string) ([]byte, error) {
	rc, _, err := k.blobs.Get(ctx, key, nil)
	if errors.Is(err, objectstore.ErrNotFound) {
		return nil, repository.ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("read package list: %w", err)
	}

	defer func() {
		_ = rc.Close()
	}()

	body, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read package list: %w", err)
	}

	return body, nil
}

func listKey(gzipHash string) string { return keptListsPrefix + "lists/" + gzipHash }

func viewKey(view, hash string) string { return keptListsPrefix + "views/" + view + "/" + hash }

// listView names what a caller sees in folder of a distribution: the lists of another view are not served to it.
func (s *Service) listView(ctx context.Context, r repository.Repository, dist, folder string) string {
	sources := s.repos.Sources(ctx, r)
	view := fmt.Sprintf("%q %q %q %q", r.Name, dist, folder, repository.SourcesKey(sources))

	if repository.AnyRestricted(ctx, sources) {
		subject := auth.FromContext(ctx).Subject()
		view += fmt.Sprintf(" %q %q", subject.User, slices.Sorted(slices.Values(subject.Groups)))
	}

	sum := sha256.Sum256([]byte(view))

	return hex.EncodeToString(sum[:])
}

// Release returns the Release file of dist and keeps the lists it names, which ListByHash serves after they change.
func (s *Service) Release(ctx context.Context, r repository.Repository, dist string) ([]byte, error) {
	d, err := s.Distribution(ctx, r, dist)
	if err != nil {
		return nil, err
	}

	for file, hash := range d.hashes {
		compressed, found := d.Files[file+".gz"]
		if !found {
			continue
		}

		view := s.listView(ctx, r, dist, path.Dir(file))
		if err := s.kept.keep(ctx, view, hash, d.hashes[file+".gz"], compressed); err != nil {
			s.log.WarnContext(ctx, "keep a package list", "repo", r.Name, "dist", dist, "list", file, "error", err)
		}
	}

	return d.Release, nil
}

// ListByHash returns the list at a by-hash address of dist: a current one, or one that a Release served before named.
func (s *Service) ListByHash(ctx context.Context, r repository.Repository, dist, file string) ([]byte, error) {
	folder, hash, found := strings.Cut(file, byHashFolder)
	if !found || !sha256Hex.MatchString(hash) {
		return nil, repository.ErrNotFound
	}

	list, err := s.kept.list(ctx, s.listView(ctx, r, dist, folder), hash)

	switch {
	case err == nil && s.listVisible(ctx, r, list):
		return list, nil
	case err != nil && !errors.Is(err, repository.ErrNotFound):
		s.log.WarnContext(ctx, "read a kept package list", "repo", r.Name, "dist", dist, "error", err)
	}

	d, err := s.Distribution(ctx, r, dist)
	if err != nil {
		return nil, err
	}

	for name, body := range d.Files {
		if d.hashes[name] == hash && path.Dir(name) == folder {
			return body, nil
		}
	}

	return nil, repository.ErrNotFound
}

// listVisible reports whether the caller may still see every package of a kept list.
func (s *Service) listVisible(ctx context.Context, r repository.Repository, list []byte) bool {
	sources := s.repos.Sources(ctx, r)
	if !repository.AnyRestricted(ctx, sources) {
		return true
	}

	if bytes.HasPrefix(list, []byte("\x1f\x8b")) {
		plain, err := ReadIndex("Packages.gz", bytes.NewReader(list))
		if err != nil {
			return false
		}

		list = plain
	}

	for _, paragraph := range Paragraphs(list) {
		if !slices.ContainsFunc(sources, func(m repository.Source) bool {
			return !m.Hides(Field(paragraph, "Package")) &&
				repository.Visible(ctx, m.Name, Field(paragraph, "Filename"))
		}) {
			return false
		}
	}

	return true
}
