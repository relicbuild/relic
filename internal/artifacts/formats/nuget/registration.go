package nuget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sync/errgroup"

	"relic/internal/artifacts/repository"
)

const maxRegistrationPages = 512

var registrationTypes = []string{
	"RegistrationsBaseUrl/3.6.0",
	"RegistrationsBaseUrl/Versioned",
	"RegistrationsBaseUrl/3.4.0",
	"RegistrationsBaseUrl",
	"RegistrationsBaseUrl/3.0.0-rc",
	"RegistrationsBaseUrl/3.0.0-beta",
}

// RegisteredVersion is a package version and whether its publisher lists it.
type RegisteredVersion struct {
	Version string
	Listed  bool
}

type registrationPage struct {
	ID    string `json:"@id"`
	Items []struct {
		CatalogEntry struct {
			Version string `json:"version"`
			Listed  *bool  `json:"listed"`
		} `json:"catalogEntry"`
	} `json:"items"`
}

type registrationIndex struct {
	Items []registrationPage `json:"items"`
}

func (i registrationIndex) unlisted() map[string]bool {
	versions := map[string]bool{}

	for _, page := range i.Items {
		for _, item := range page.Items {
			if item.CatalogEntry.Listed != nil && !*item.CatalogEntry.Listed {
				versions[strings.ToLower(normalizeVersion(item.CatalogEntry.Version))] = true
			}
		}
	}

	return versions
}

// RegisteredVersions is Versions with the listed state of each version, a
// remote repository's as its upstream gives it.
func (s *Service) RegisteredVersions(
	ctx context.Context,
	r repository.Repository,
	id string,
) ([]RegisteredVersion, error) {
	versions, members, err := s.memberVersions(ctx, r, id)
	if err != nil {
		return nil, err
	}

	unlisted := map[string]map[string]bool{}
	registered := make([]RegisteredVersion, 0, len(versions))

	for _, version := range versions {
		member := members[version]

		if _, isRead := unlisted[member.Name]; !isRead && member.Class == repository.ClassRemote {
			unlisted[member.Name] = s.unlistedVersions(ctx, member, strings.ToLower(id))
		}

		registered = append(registered, RegisteredVersion{
			Version: version,
			Listed:  !unlisted[member.Name][normalizeVersion(version)],
		})
	}

	return registered, nil
}

func (s *Service) unlistedVersions(ctx context.Context, r repository.Repository, lower string) map[string]bool {
	index, err := s.registration(ctx, r, lower)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			s.log.WarnContext(ctx, "nuget: listed state unavailable", "repo", r.Name, "id", lower, "error", err)
		}

		return nil
	}

	return index.unlisted()
}

func (s *Service) registration(
	ctx context.Context,
	r repository.Repository,
	lower string,
) (registrationIndex, error) {
	services, err := s.serviceIndex(ctx, r)
	if err != nil {
		return registrationIndex{}, err
	}

	address := services.address(registrationTypes...)
	if address == "" {
		return registrationIndex{}, ErrNotFound
	}

	folder := ".nuget/" + lower + "/registration/"

	var index registrationIndex
	if err := s.upstreamDocument(ctx, r, repository.UpstreamFile{
		URL:  strings.TrimSuffix(address, "/") + "/" + lower + "/index.json",
		Path: folder + "index.json",
	}, &index); err != nil {
		return registrationIndex{}, err
	}

	if len(index.Items) > maxRegistrationPages {
		return registrationIndex{}, fmt.Errorf(
			"%w: the registration of %s has %d pages",
			repository.ErrUpstream,
			lower,
			len(index.Items),
		)
	}

	pages, pagesCtx := errgroup.WithContext(ctx)
	pages.SetLimit(v2Concurrency)

	for i := range index.Items {
		page := &index.Items[i]
		if len(page.Items) > 0 {
			continue
		}

		pages.Go(func() error {
			if !isWebAddress(page.ID) {
				return fmt.Errorf("%w: a registration page of %s has no address", repository.ErrUpstream, lower)
			}

			sum := sha256.Sum256([]byte(page.ID))

			return s.upstreamDocument(pagesCtx, r, repository.UpstreamFile{
				URL:  page.ID,
				Path: folder + hex.EncodeToString(sum[:]) + ".json",
			}, page)
		})
	}

	if err := pages.Wait(); err != nil {
		return registrationIndex{}, err
	}

	return index, nil
}
