// Package gomod implements the Go module proxy protocol (GOPROXY) on Relic
// repositories.
package gomod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/telemetry"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// Format is the repository format this package serves.
const Format = repository.FormatGoModules

const (
	maxListBytes = 4 << 20
	maxInfoBytes = 1 << 20

	queryMaxAge = time.Minute
)

// ErrNotFound is returned when a module or version is unknown.
var ErrNotFound = errors.New("module or version not found")

var errInvalidInfo = errors.New("invalid .info")

// Info is a version's .info document.
type Info struct {
	Version string
	Time    time.Time
}

// Service implements the proxy protocol on top of repo.Service.
type Service struct {
	repos *repository.Service
	log   *slog.Logger
}

// NewService returns a Service.
func NewService(repos *repository.Service, log *slog.Logger) *Service {
	repos.RegisterMetadata(func(name string) bool {
		return name == "list" || name == "@latest"
	})
	repos.RegisterMetadataPaths(Format, func(p string) bool {
		_, name, _ := strings.Cut(p, "/@v/")
		query, isInfo := strings.CutSuffix(name, ".info")

		return isInfo && ValidQuery(query)
	})
	repos.RegisterPackageNames(Format, func(p string) []string {
		escaped, _, _ := strings.Cut(p, "/@")

		mod, ok := ModulePath(escaped)
		if !ok {
			return nil
		}

		return []string{
			mod,
		}
	})

	return &Service{
		repos: repos,
		log:   log,
	}
}

// ValidModule reports whether escaped is a case-encoded module path.
func ValidModule(escaped string) bool {
	_, ok := ModulePath(escaped)
	return ok
}

// ModulePath returns the module path the case-encoded path escaped stands
// for, and whether it is one.
func ModulePath(escaped string) (string, bool) {
	p, err := module.UnescapePath(escaped)
	return p, err == nil && module.CheckPath(p) == nil
}

// ValidVersion reports whether v is a canonical module version.
func ValidVersion(v string) bool {
	return semver.IsValid(v) && semver.Canonical(v) == strings.TrimSuffix(v, "+incompatible")
}

// ParseVersion returns the version the case-encoded version escaped stands
// for, and whether it is a canonical one.
func ParseVersion(escaped string) (string, bool) {
	v, err := module.UnescapeVersion(escaped)
	return v, err == nil && ValidVersion(v)
}

// StoredVersion returns the case-encoded form a version is stored under,
// given plain or case-encoded, and whether name is either.
func StoredVersion(name string) (string, bool) {
	if _, ok := ParseVersion(name); ok {
		return name, true
	}

	escaped, err := module.EscapeVersion(name)

	return escaped, err == nil && ValidVersion(name)
}

func versionPath(r repository.Repository, mod, version, ext string) (string, bool) {
	escaped, err := module.EscapeVersion(version)
	return pathIn(r, mod) + "/@v/" + escaped + ext, err == nil
}

func isVisible(ctx context.Context, r repository.Repository, mod, version string) bool {
	p, ok := versionPath(r, mod, version, ".zip")
	return ok && repository.Visible(ctx, r.Name, p)
}

var queryPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,254}$`)

// ValidQuery reports whether escaped is a case-encoded version query that is
// not a version: a branch, a tag or a commit.
func ValidQuery(escaped string) bool {
	query, err := module.UnescapeVersion(escaped)

	return err == nil && queryPattern.MatchString(query) && !strings.Contains(query, "..") && !ValidVersion(query)
}

func pathIn(r repository.Repository, mod string) string {
	if r.Class == "remote" {
		return mod
	}

	if p, err := module.UnescapePath(mod); err == nil {
		return p
	}

	return mod
}

// List returns the module's versions, sorted by semver.
func (s *Service) List(ctx context.Context, r repository.Repository, mod string) ([]string, error) {
	var (
		versions    []string
		upstreamErr error
	)

	found := false

	for _, m := range s.repos.Flatten(ctx, r, mod) {
		vs, err := s.listOne(ctx, m, mod)
		switch {
		case err == nil:
			found = true
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case !errors.Is(err, ErrNotFound):
			return nil, err
		}

		versions = append(versions, vs...)
	}

	switch {
	case len(versions) == 0 && upstreamErr != nil:
		return nil, upstreamErr
	case !found:
		return nil, ErrNotFound
	}

	semver.Sort(versions)

	return slices.Compact(versions), nil
}

func (s *Service) listOne(ctx context.Context, r repository.Repository, mod string) ([]string, error) {
	if r.Class == "remote" {
		item, err := s.repos.Resolve(ctx, r.Name, pathIn(r, mod)+"/@v/list")
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrNotFound
		}

		if err != nil {
			return nil, err
		}

		body, err := s.read(ctx, item, maxListBytes)
		if err != nil {
			return nil, err
		}

		var out []string

		restricted := repository.Restricted(ctx, r.Name)
		for v := range strings.FieldsSeq(string(body)) {
			if ValidVersion(v) && (!restricted || isVisible(ctx, r, mod, v)) {
				out = append(out, v)
			}
		}

		return out, nil
	}

	dir, err := s.repos.Stat(ctx, r.Name, pathIn(r, mod)+"/@v")
	if errors.Is(err, repository.ErrNotFound) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, err
	}

	children, err := s.repos.Children(ctx, dir)
	if err != nil {
		return nil, err
	}

	var out []string

	for _, c := range children {
		escaped, isZip := strings.CutSuffix(c.Name, ".zip")
		if v, ok := ParseVersion(escaped); isZip && ok {
			out = append(out, v)
		}
	}

	return out, nil
}

// Latest returns the newest version: the highest release, else the highest
// pre-release.
func (s *Service) Latest(ctx context.Context, r repository.Repository, mod string) (Info, error) {
	versions, err := s.List(ctx, r, mod)
	if err != nil {
		return Info{}, err
	}

	if len(versions) == 0 {
		var upstreamErr error

		for _, m := range s.repos.Flatten(ctx, r, mod) {
			if m.Class != "remote" {
				continue
			}

			item, err := s.repos.Resolve(ctx, m.Name, pathIn(m, mod)+"/@latest")
			switch {
			case err == nil:
				return s.decodeInfo(ctx, item, "")
			case errors.Is(err, repository.ErrUpstream):
				upstreamErr = err
			case !errors.Is(err, repository.ErrNotFound):
				return Info{}, err
			}
		}

		if upstreamErr != nil {
			return Info{}, upstreamErr
		}

		return Info{}, ErrNotFound
	}

	latest := versions[len(versions)-1]
	for _, version := range slices.Backward(versions) {
		if semver.Prerelease(version) == "" {
			latest = version
			break
		}
	}

	return s.Info(ctx, r, mod, latest)
}

// Query returns the version the upstreams of r's remote members resolve
// query to: a case-encoded branch, tag or commit.
func (s *Service) Query(ctx context.Context, r repository.Repository, mod, query string) (Info, error) {
	if !ValidQuery(query) {
		return Info{}, ErrNotFound
	}

	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, mod) {
		if m.Class != repository.ClassRemote || m.Upstream().URL == "" {
			continue
		}

		info, err := s.queryOne(ctx, m, mod, query)
		switch {
		case err == nil && isVisible(ctx, m, mod, info.Version):
			return info, nil
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case err != nil && !errors.Is(err, repository.ErrNotFound):
			return Info{}, err
		}
	}

	if upstreamErr != nil {
		return Info{}, upstreamErr
	}

	return Info{}, ErrNotFound
}

func (s *Service) queryOne(ctx context.Context, m repository.Repository, mod, query string) (Info, error) {
	p := pathIn(m, mod) + "/@v/" + query + ".info"

	item, err := s.repos.ResolveUpstream(ctx, m, repository.UpstreamFile{
		URL:      strings.TrimSuffix(m.Upstream().URL, "/") + "/" + p,
		Path:     p,
		Metadata: true,
		MaxAge:   queryMaxAge,
		MaxBytes: maxInfoBytes,
	})
	if err != nil {
		return Info{}, err
	}

	return s.decodeInfo(ctx, item, "")
}

// Info returns a version's .info document, synthesized from the stored
// .zip's creation time when no readable .info was deployed.
func (s *Service) Info(ctx context.Context, r repository.Repository, mod, version string) (Info, error) {
	item, err := s.File(ctx, r, mod, version, ".info")
	if err == nil {
		var info Info

		info, err = s.decodeInfo(ctx, item, version)
		if err == nil {
			return info, nil
		}
	}

	if !errors.Is(err, ErrNotFound) && !errors.Is(err, errInvalidInfo) {
		return Info{}, err
	}

	zip, err := s.File(ctx, r, mod, version, ".zip")
	if err != nil {
		return Info{}, err
	}

	return Info{
		Version: version,
		Time:    zip.Created.UTC(),
	}, nil
}

// File finds the file of version with the extension ext through r's members.
func (s *Service) File(
	ctx context.Context,
	r repository.Repository,
	mod, version, ext string,
) (repository.Item, error) {
	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, mod) {
		p, ok := versionPath(m, mod, version, ext)
		if !ok {
			return repository.Item{}, ErrNotFound
		}

		item, err := s.repos.Resolve(ctx, m.Name, p)
		switch {
		case err == nil:
			return item, nil
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case !errors.Is(err, repository.ErrNotFound):
			return repository.Item{}, err
		}
	}

	if upstreamErr != nil {
		return repository.Item{}, upstreamErr
	}

	return repository.Item{}, ErrNotFound
}

func (s *Service) decodeInfo(ctx context.Context, item repository.Item, version string) (Info, error) {
	body, err := s.read(ctx, item, maxInfoBytes)
	if err != nil {
		return Info{}, err
	}

	var info Info

	isReadable := json.Unmarshal(body, &info) == nil && ValidVersion(info.Version)
	if isReadable && (version == "" || info.Version == version) {
		return info, nil
	}

	r, err := s.repos.GetRepository(ctx, item.Repository)

	switch isRemote := err == nil && r.Class == repository.ClassRemote; {
	case isRemote && isReadable:
		return info, nil
	case isRemote:
		return Info{}, fmt.Errorf("%w: invalid .info at %s/%s", repository.ErrUpstream, item.Repository, item.Path())
	default:
		return Info{}, fmt.Errorf("%w at %s/%s", errInvalidInfo, item.Repository, item.Path())
	}
}

func (s *Service) read(ctx context.Context, item repository.Item, limit int64) ([]byte, error) {
	rc, err := s.repos.Open(ctx, item, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = rc.Close()
	}()

	return io.ReadAll(io.LimitReader(rc, limit))
}

var sumDBs = map[string]bool{
	"sum.golang.org":       true,
	"sum.golang.google.cn": true,
}

var sumDBPath = regexp.MustCompile(
	`^(latest|lookup/[A-Za-z0-9._~!/+-]+@[A-Za-z0-9._+-]+|tile/[0-9]+/(data|[0-9]+)/(x[0-9]{3}/)*[0-9]{3}(\.p/[0-9]+)?)$`,
)

func validSumDBPath(p string) bool {
	return sumDBPath.MatchString(p) && !strings.Contains(p, "..")
}

// SumDBRemote returns the remote Go repository r proxies checksum database
// name through: r itself or its first remote member.
func (s *Service) SumDBRemote(ctx context.Context, r repository.Repository, name string) (repository.Repository, bool) {
	if !sumDBs[name] {
		return repository.Repository{}, false
	}

	for _, m := range s.repos.Flatten(ctx, r, "") {
		if m.Class == "remote" {
			return m, true
		}
	}

	return repository.Repository{}, false
}

// sumDBFile is file p of checksum database name. A lookup answer holds the
// signed tree head of its day, so it changes; tiles never do.
func sumDBFile(name, p string) repository.UpstreamFile {
	return repository.UpstreamFile{
		URL:      "https://" + name + "/" + p,
		Path:     ".sumdb/" + name + "/" + p,
		Metadata: strings.HasPrefix(p, "lookup/"),
	}
}

// SumDB fetches p (latest, lookup/… or tile/…) of checksum database name
// through remote m.
func (s *Service) SumDB(ctx context.Context, m repository.Repository, name, p string) (repository.Item, []byte, error) {
	if !sumDBs[name] || !validSumDBPath(p) {
		return repository.Item{}, nil, ErrNotFound
	}

	file := sumDBFile(name, p)
	u := file.URL

	if p != "latest" {
		item, err := s.repos.ResolveUpstream(ctx, m, file)
		if errors.Is(err, repository.ErrNotFound) {
			err = ErrNotFound
		}

		return item, nil, err
	}

	if s.repos.UpstreamOf(m).Offline {
		return repository.Item{}, nil, ErrNotFound
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return repository.Item{}, nil, err
	}

	req.Header.Set("User-Agent", repository.UserAgent)

	resp, err := s.repos.UpstreamClient().Do(req.WithContext(telemetry.WithUpstream(ctx, m.Name, string(m.Format))))
	if err != nil {
		return repository.Item{}, nil, fmt.Errorf("%w: %w", repository.ErrUpstream, err)
	}

	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return repository.Item{}, nil, fmt.Errorf("%w: %s returned %s", repository.ErrUpstream, u, resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return repository.Item{}, nil, fmt.Errorf("%w: %w", repository.ErrUpstream, err)
	}

	return repository.Item{}, body, nil
}
