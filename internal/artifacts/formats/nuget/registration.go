package nuget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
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

// RegisteredVersion is a package version and what its publisher's registry says of it.
type RegisteredVersion struct {
	Version         string
	Listed          bool
	Vulnerabilities []VersionVulnerability
	Deprecation     *Deprecation
}

// VersionVulnerability is an advisory that affects a version.
type VersionVulnerability struct {
	AdvisoryURL string `json:"advisoryUrl"`
	Severity    string `json:"severity"`
}

// Deprecation says why a version is deprecated and what replaces it.
type Deprecation struct {
	Reasons          []string          `json:"reasons"`
	Message          string            `json:"message,omitempty"`
	AlternatePackage *AlternatePackage `json:"alternatePackage,omitempty"`
}

// AlternatePackage is the package that replaces a deprecated one.
type AlternatePackage struct {
	ID    string `json:"id"`
	Range string `json:"range"`
}

type catalogEntry struct {
	Version         string          `json:"version"`
	Listed          *bool           `json:"listed"`
	Vulnerabilities json.RawMessage `json:"vulnerabilities"`
	Deprecation     json.RawMessage `json:"deprecation"`
}

func (e catalogEntry) isListed() bool { return e.Listed == nil || *e.Listed }

func (e catalogEntry) vulnerabilities() []VersionVulnerability {
	var upstream []struct {
		AdvisoryURL string          `json:"advisoryUrl"`
		Severity    json.RawMessage `json:"severity"`
	}
	if len(e.Vulnerabilities) == 0 || json.Unmarshal(e.Vulnerabilities, &upstream) != nil {
		return nil
	}

	var vulnerabilities []VersionVulnerability

	for _, vulnerability := range upstream {
		severity, err := strconv.ParseUint(strings.Trim(string(vulnerability.Severity), `"`), 10, 8)
		if err != nil || !isWebAddress(vulnerability.AdvisoryURL) {
			continue
		}

		vulnerabilities = append(vulnerabilities, VersionVulnerability{
			AdvisoryURL: vulnerability.AdvisoryURL,
			Severity:    strconv.FormatUint(severity, 10),
		})
	}

	return vulnerabilities
}

func (e catalogEntry) deprecation() *Deprecation {
	var deprecation *Deprecation
	if len(e.Deprecation) == 0 || json.Unmarshal(e.Deprecation, &deprecation) != nil || deprecation == nil {
		return nil
	}

	if deprecation.Reasons == nil {
		deprecation.Reasons = []string{}
	}

	if deprecation.AlternatePackage != nil && !ValidID(deprecation.AlternatePackage.ID) {
		deprecation.AlternatePackage = nil
	}

	return deprecation
}

type registrationPage struct {
	ID    string `json:"@id"`
	Items []struct {
		CatalogEntry catalogEntry `json:"catalogEntry"`
	} `json:"items"`
}

type registrationIndex struct {
	Items []registrationPage `json:"items"`
}

func (i registrationIndex) entries() map[string]catalogEntry {
	entries := map[string]catalogEntry{}

	for _, page := range i.Items {
		for _, item := range page.Items {
			entries[strings.ToLower(normalizeVersion(item.CatalogEntry.Version))] = item.CatalogEntry
		}
	}

	return entries
}

// RegisteredVersions is Versions with the listed state, vulnerabilities and
// deprecation of each version, a remote repository's as its upstream gives them.
func (s *Service) RegisteredVersions(
	ctx context.Context,
	r repository.Repository,
	id string,
) ([]RegisteredVersion, error) {
	versions, members, err := s.memberVersions(ctx, r, id)
	if err != nil {
		return nil, err
	}

	upstream := map[string]map[string]catalogEntry{}
	registered := make([]RegisteredVersion, 0, len(versions))

	for _, version := range versions {
		member := members[version]

		if _, isRead := upstream[member.Name]; !isRead && member.Class == repository.ClassRemote {
			upstream[member.Name] = s.upstreamEntries(ctx, member, strings.ToLower(id))
		}

		entry := upstream[member.Name][normalizeVersion(version)]

		registered = append(registered, RegisteredVersion{
			Version:         version,
			Listed:          entry.isListed(),
			Vulnerabilities: entry.vulnerabilities(),
			Deprecation:     entry.deprecation(),
		})
	}

	return registered, nil
}

func (s *Service) unlistedVersions(ctx context.Context, r repository.Repository, lower string) map[string]bool {
	unlisted := map[string]bool{}

	for version, entry := range s.upstreamEntries(ctx, r, lower) {
		if !entry.isListed() {
			unlisted[version] = true
		}
	}

	return unlisted
}

func (s *Service) upstreamEntries(
	ctx context.Context,
	r repository.Repository,
	lower string,
) map[string]catalogEntry {
	index, err := s.registration(ctx, r, lower)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			s.log.WarnContext(
				ctx,
				"nuget: upstream registration unavailable",
				"repo",
				r.Name,
				"id",
				lower,
				"error",
				err,
			)
		}

		return nil
	}

	return index.entries()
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
