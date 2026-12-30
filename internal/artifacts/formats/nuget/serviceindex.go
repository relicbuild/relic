package nuget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"relic/internal/artifacts/repository"
)

const (
	maxUpstreamDocumentBytes = 16 << 20
	serviceFolder            = ".nuget/.service/"
)

type serviceResource struct {
	ID   string `json:"@id"`
	Type string `json:"@type"`
}

type serviceIndex struct {
	Resources []serviceResource `json:"resources"`
}

func (i serviceIndex) address(types ...string) string {
	for _, resourceType := range types {
		for _, resource := range i.Resources {
			if resource.Type == resourceType && isWebAddress(resource.ID) {
				return resource.ID
			}
		}
	}

	return ""
}

func (i serviceIndex) searchAddress() string {
	for _, resource := range i.Resources {
		if strings.HasPrefix(resource.Type, "SearchQueryService") && isWebAddress(resource.ID) {
			return resource.ID
		}
	}

	return ""
}

func isWebAddress(address string) bool {
	return strings.HasPrefix(address, "https://") || strings.HasPrefix(address, "http://")
}

func (s *Service) serviceIndex(ctx context.Context, r repository.Repository) (serviceIndex, error) {
	address := strings.TrimSuffix(s.repos.UpstreamOf(r).URL, "/")
	switch {
	case strings.Contains(address, "nuget.org"):
		address = "https://api.nuget.org/v3/index.json"
	case !strings.HasSuffix(address, "/index.json"):
		address += "/index.json"
	}

	var index serviceIndex

	err := s.upstreamDocument(ctx, r, repository.UpstreamFile{
		URL:  address,
		Path: serviceFolder + "index.json",
	}, &index)
	if err != nil {
		return serviceIndex{}, fmt.Errorf("service index of %s: %w", r.Name, err)
	}

	return index, nil
}

func (s *Service) upstreamDocument(
	ctx context.Context,
	r repository.Repository,
	file repository.UpstreamFile,
	document any,
) error {
	file.Metadata = true
	file.MaxBytes = maxUpstreamDocumentBytes

	item, err := s.repos.ResolveUpstream(ctx, r, file)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrNotFound
	}

	if err != nil {
		return err
	}

	rc, err := s.repos.Open(ctx, item, nil)
	if err != nil {
		return err
	}

	defer func() {
		_ = rc.Close()
	}()

	if err := json.NewDecoder(io.LimitReader(rc, maxUpstreamDocumentBytes)).Decode(document); err != nil {
		return fmt.Errorf("%w: %s of %s: %w", repository.ErrUpstream, file.Path, r.Name, err)
	}

	return nil
}
