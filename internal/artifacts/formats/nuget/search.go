package nuget

import (
	"context"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"relic/internal/artifacts/repository"
)

// SearchResult is one package in search results.
type SearchResult struct {
	ID       string
	Versions []string
}

type searchHits struct {
	byID     map[string]*SearchResult
	cachedIn map[storedPackage][]repository.Repository
	listed   map[storedPackage]bool
}

func newSearchHits() searchHits {
	return searchHits{
		byID:     map[string]*SearchResult{},
		cachedIn: map[storedPackage][]repository.Repository{},
		listed:   map[storedPackage]bool{},
	}
}

func (h searchHits) add(id string, versions ...string) {
	for _, version := range versions {
		h.listed[h.record(id, version)] = true
	}
}

func (h searchHits) addCached(remote repository.Repository, p storedPackage) {
	key := h.record(p.id, p.version)
	h.cachedIn[key] = append(h.cachedIn[key], remote)
}

func (h searchHits) record(id, version string) storedPackage {
	key := storedPackage{
		id:      strings.ToLower(id),
		version: strings.ToLower(version),
	}

	result, ok := h.byID[key.id]
	if !ok {
		result = &SearchResult{
			ID: id,
		}
		h.byID[key.id] = result
	}

	result.Versions = append(result.Versions, key.version)

	return key
}

func (s *Service) withoutUnlisted(ctx context.Context, hits searchHits, results []SearchResult) []SearchResult {
	var lookups errgroup.Group
	lookups.SetLimit(v2Concurrency)

	for i := range results {
		result := &results[i]

		lookups.Go(func() error {
			result.Versions = s.listedVersions(ctx, hits, *result)

			return nil
		})
	}

	_ = lookups.Wait()

	return slices.DeleteFunc(results, func(result SearchResult) bool {
		return len(result.Versions) == 0
	})
}

func (s *Service) listedVersions(ctx context.Context, hits searchHits, result SearchResult) []string {
	lower := strings.ToLower(result.ID)
	unlisted := map[string]map[string]bool{}

	return slices.DeleteFunc(result.Versions, func(version string) bool {
		key := storedPackage{
			id:      lower,
			version: version,
		}
		if hits.listed[key] {
			return false
		}

		for _, remote := range hits.cachedIn[key] {
			if _, isRead := unlisted[remote.Name]; !isRead {
				unlisted[remote.Name] = s.unlistedVersions(ctx, remote, lower)
			}

			if !unlisted[remote.Name][normalizeVersion(version)] {
				return false
			}
		}

		return true
	})
}
