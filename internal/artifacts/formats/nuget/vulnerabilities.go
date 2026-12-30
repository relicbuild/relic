package nuget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"relic/internal/artifacts/repository"
)

// VulnerabilityInfoType is the service index resource of the vulnerability pages.
const VulnerabilityInfoType = "VulnerabilityInfo/6.7.0"

const (
	maxVulnerabilityPages      = 64
	vulnerabilityLookupTimeout = 5 * time.Second
)

// VulnerabilityPage is a page of known vulnerabilities and when it last changed.
type VulnerabilityPage struct {
	ID      string
	Updated time.Time
}

// Vulnerability is an advisory and the version range it affects.
type Vulnerability struct {
	URL      string `json:"url"`
	Severity int    `json:"severity"`
	Versions string `json:"versions"`
}

type upstreamVulnerabilityPage struct {
	Name    string    `json:"@name"`
	Address string    `json:"@id"`
	Updated time.Time `json:"@updated"`
}

func (p upstreamVulnerabilityPage) id(member string) string {
	sum := sha256.Sum256([]byte(member + "\x00" + p.Name))

	return hex.EncodeToString(sum[:8])
}

// HasVulnerabilities reports whether an upstream of r publishes known vulnerabilities.
func (s *Service) HasVulnerabilities(ctx context.Context, r repository.Repository) bool {
	ctx, cancel := context.WithTimeout(ctx, vulnerabilityLookupTimeout)
	defer cancel()

	for _, m := range s.repos.Flatten(ctx, r, "") {
		if m.Class != repository.ClassRemote {
			continue
		}

		services, err := s.serviceIndex(ctx, m)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				s.log.WarnContext(ctx, "nuget: service index unavailable", "repo", m.Name, "error", err)
			}

			continue
		}

		if services.address(VulnerabilityInfoType) != "" {
			return true
		}
	}

	return false
}

// VulnerabilityPages lists the vulnerability pages of r's remote members.
func (s *Service) VulnerabilityPages(ctx context.Context, r repository.Repository) ([]VulnerabilityPage, error) {
	var (
		pages       []VulnerabilityPage
		upstreamErr error
	)

	for _, m := range s.repos.Flatten(ctx, r, "") {
		upstream, err := s.upstreamVulnerabilityPages(ctx, m)
		switch {
		case errors.Is(err, repository.ErrUpstream):
			s.log.WarnContext(ctx, "nuget: vulnerabilities unavailable", "repo", m.Name, "error", err)

			upstreamErr = err
		case err != nil && !errors.Is(err, ErrNotFound):
			return nil, err
		}

		for _, page := range upstream {
			pages = append(pages, VulnerabilityPage{
				ID:      page.id(m.Name),
				Updated: page.Updated,
			})
		}
	}

	if len(pages) > 0 {
		return pages, nil
	}

	if upstreamErr != nil {
		return nil, upstreamErr
	}

	return nil, ErrNotFound
}

// Vulnerabilities returns the vulnerabilities of the page pageID by package
// id, without the packages r resolves from its local members only.
func (s *Service) Vulnerabilities(
	ctx context.Context,
	r repository.Repository,
	pageID string,
) (map[string][]Vulnerability, error) {
	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, "") {
		upstream, err := s.upstreamVulnerabilityPages(ctx, m)
		if errors.Is(err, repository.ErrUpstream) {
			upstreamErr = err
			continue
		}

		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}

		i := slices.IndexFunc(upstream, func(page upstreamVulnerabilityPage) bool {
			return page.id(m.Name) == pageID
		})
		if i < 0 {
			continue
		}

		var byID map[string][]Vulnerability
		if err := s.upstreamDocument(ctx, m, repository.UpstreamFile{
			URL:    upstream[i].Address,
			Path:   serviceFolder + "vulnerabilities/" + pageID + ".json",
			MaxAge: time.Since(upstream[i].Updated),
		}, &byID); err != nil {
			return nil, err
		}

		return s.servedVulnerabilities(ctx, r, m.Name, byID), nil
	}

	if upstreamErr != nil {
		return nil, upstreamErr
	}

	return nil, ErrNotFound
}

func (s *Service) servedVulnerabilities(
	ctx context.Context,
	r repository.Repository,
	member string,
	byID map[string][]Vulnerability,
) map[string][]Vulnerability {
	var sources []repository.Source

	for _, source := range s.repos.Sources(ctx, r) {
		if source.Name == member {
			sources = append(sources, source)
		}
	}

	served := make(map[string][]Vulnerability, len(byID))

	for id, vulnerabilities := range byID {
		isServed := slices.ContainsFunc(sources, func(source repository.Source) bool {
			return !source.Hides(id)
		})
		if !ValidID(id) || !isServed {
			continue
		}

		vulnerabilities = slices.DeleteFunc(vulnerabilities, func(v Vulnerability) bool {
			return !isWebAddress(v.URL)
		})
		if len(vulnerabilities) > 0 {
			served[id] = vulnerabilities
		}
	}

	return served
}

func (s *Service) upstreamVulnerabilityPages(
	ctx context.Context,
	r repository.Repository,
) ([]upstreamVulnerabilityPage, error) {
	if r.Class != repository.ClassRemote {
		return nil, ErrNotFound
	}

	services, err := s.serviceIndex(ctx, r)
	if err != nil {
		return nil, err
	}

	address := services.address(VulnerabilityInfoType)
	if address == "" {
		return nil, ErrNotFound
	}

	var pages []upstreamVulnerabilityPage
	if err := s.upstreamDocument(ctx, r, repository.UpstreamFile{
		URL:  address,
		Path: serviceFolder + "vulnerabilities/index.json",
	}, &pages); err != nil {
		return nil, err
	}

	if len(pages) > maxVulnerabilityPages || slices.ContainsFunc(pages, func(page upstreamVulnerabilityPage) bool {
		return page.Name == "" || !isWebAddress(page.Address)
	}) {
		return nil, fmt.Errorf("%w: unexpected vulnerability index of %s", repository.ErrUpstream, r.Name)
	}

	return pages, nil
}
