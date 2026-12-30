package npm

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/telemetry"
)

// Manifest returns the JSON manifest of the version of name that selector, a version or a dist-tag, stands for in
// repoKey; callers must not modify it.
func (s *Service) Manifest(ctx context.Context, repoKey, name, selector, tarballBase string) ([]byte, error) {
	d, err := s.document(ctx, repoKey, name, tarballBase)
	if err != nil {
		return nil, err
	}

	version, ok := d.version(selector)
	if !ok {
		return nil, ErrNotFound
	}

	if d.remote != nil {
		return s.remoteManifest(ctx, d.remote, version)
	}

	versions, _ := d.local["versions"].(map[string]any)

	return json.Marshal(versions[version])
}

func (d document) version(selector string) (string, bool) {
	if d.remote != nil {
		if d.remote.kept[selector] {
			return selector, true
		}

		tagged := d.remote.tags[selector]

		return tagged, d.remote.kept[tagged]
	}

	versions, _ := d.local["versions"].(map[string]any)
	if _, ok := versions[selector]; ok {
		return selector, true
	}

	tags, _ := d.local["dist-tags"].(map[string]any)
	tagged, _ := tags[selector].(string)
	_, ok := versions[tagged]

	return tagged, ok
}

func (s *Service) remoteManifest(ctx context.Context, p *remotePackument, version string) ([]byte, error) {
	return s.documents.get(ctx, p.key()+"\x00"+version, func(ctx context.Context) ([]byte, error) {
		return s.renderManifest(ctx, p, version)
	})
}

func (s *Service) renderManifest(ctx context.Context, p *remotePackument, version string) (body []byte, err error) {
	ctx, span := telemetry.Tracer().Start(ctx, "npm.RenderManifest")
	defer func() {
		telemetry.End(span, err)
	}()

	rc, err := s.repos.Open(ctx, p.item, nil)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = rc.Close()
	}()

	var out bytes.Buffer

	dec := packumentDecoder(io.LimitReader(rc, maxPackumentBytes))

	err = eachMember(dec, func(key string) error {
		if key != "versions" || dec.PeekKind() != '{' {
			return dec.SkipValue()
		}

		return eachMember(dec, func(candidate string) error {
			if candidate != version {
				return dec.SkipValue()
			}

			out.Reset()

			return p.renderVersion(
				dec,
				jsontext.NewEncoder(&out, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)),
				version,
			)
		})
	})
	if err != nil {
		return nil, fmt.Errorf("%w: invalid packument: %w", repository.ErrUpstream, err)
	}

	if out.Len() == 0 {
		return nil, ErrNotFound
	}

	return out.Bytes(), nil
}
