package repository

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
	"uuid"

	"relic/internal/platform/database"
)

const maxValidators = 10_000

// validator is what an upstream said about the version of a file that is
// cached, so that it can answer whether the file changed since.
type validator struct {
	url, sha256        string
	etag, lastModified string
}

type validatorCache struct {
	mu     sync.Mutex
	values map[uuid.UUID]validator
}

// condition makes a request for file conditional when its cached version is
// the one the upstream described.
func (c *validatorCache) condition(header http.Header, file UpstreamFile) {
	c.mu.Lock()
	defer c.mu.Unlock()

	v, ok := c.values[file.cached.ID]
	if !ok || v.url != file.URL || v.sha256 != file.cached.Checksums.SHA256 {
		return
	}

	if v.etag != "" {
		header.Set("If-None-Match", v.etag)
		return
	}

	header.Set("If-Modified-Since", v.lastModified)
}

// remember keeps what the upstream said about item. A Last-Modified time has
// a resolution of a second, so a recent one does not identify a version.
func (c *validatorCache) remember(file UpstreamFile, item Item, header http.Header) {
	v := validator{
		url:          file.URL,
		sha256:       item.Checksums.SHA256,
		etag:         header.Get("ETag"),
		lastModified: header.Get("Last-Modified"),
	}

	if v.etag == "" {
		modified, modifiedErr := http.ParseTime(v.lastModified)

		answered, answeredErr := http.ParseTime(header.Get("Date"))
		if modifiedErr != nil || answeredErr != nil || answered.Sub(modified) < time.Minute {
			return
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.values == nil || len(c.values) >= maxValidators {
		c.values = map[uuid.UUID]validator{}
	}

	c.values[item.ID] = v
}

func (c *validatorCache) forget(id uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.values, id)
}

// revalidate starts a new cache period for a file its upstream did not change.
func (s *Service) revalidate(ctx context.Context, r Repository, file UpstreamFile) (Item, error) {
	item := file.cached
	item.Updated = s.now()

	rows, err := s.db.RevalidateItem(ctx, database.RevalidateItemParams{
		Now:    item.Updated,
		ID:     item.ID,
		Sha256: &item.Checksums.SHA256,
	})
	if err == nil && rows == 0 {
		err = fmt.Errorf("%w: %s/%s is no longer cached", ErrUpstream, r.Name, file.Path)
	}

	if err != nil {
		s.validators.forget(item.ID)
		return Item{}, err
	}

	return item, nil
}
