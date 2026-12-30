// Package gems implements RubyGems repositories on Relic: gem push, the
// compact index
// (versions, info/<name>) bundler and RubyGems 3 use, the full index
// (specs.4.8.gz and quick gemspecs, in Ruby's Marshal format) and the
// dependency API.
package gems

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/md5" //nolint:gosec // the compact index uses MD5 as a cache key
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"relic/internal/artifacts/repository"

	"go.yaml.in/yaml/v3"
)

// Format is the repository format this package serves.
const Format = repository.FormatRubyGems

// Errors mapped by the API layer.
var (
	ErrNotFound = errors.New("gem not found")
	ErrInvalid  = errors.New("invalid gem")
	ErrExists   = errors.New("gem version already exists")
)

var (
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	versionRe = regexp.MustCompile(`^[0-9]+[0-9A-Za-z.-]*$`)

	versionAndPlatform = regexp.MustCompile(`^[0-9]+(\.[0-9A-Za-z]+)*(-[A-Za-z][0-9A-Za-z_.-]*)?$`)

	platformRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	dependencyNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	operatorRe       = regexp.MustCompile(`^(=|!=|>|<|>=|<=|~>)$`)
)

const infoHeader = "---\n"

// Requirement is one version constraint, e.g. {">=", "0"}.
type Requirement struct {
	Op, Version string
}

// Dependency is a gem dependency.
type Dependency struct {
	Name         string
	Type         string
	Requirements []Requirement
}

// Spec is the metadata of one gem file.
type Spec struct {
	Name, Version, Platform    string
	Summary, Description       string
	Authors                    []string
	Email, Homepage            string
	Licenses                   []string
	RequiredRuby, RequiredGems []Requirement
	Dependencies               []Dependency
	Metadata                   map[string]string
	RubygemsVersion            string
	SHA256                     string
	Pushed                     time.Time
}

// FullName is <name>-<version>[-<platform>], the gem file's base name.
func (s Spec) FullName() string {
	if s.Platform == "" || s.Platform == "ruby" {
		return s.Name + "-" + s.Version
	}

	return s.Name + "-" + s.Version + "-" + s.Platform
}

func (s Spec) indexVersion() string {
	if s.Platform == "" || s.Platform == "ruby" {
		return s.Version
	}

	return s.Version + "-" + s.Platform
}

// Prerelease reports whether the version has a letter (RubyGems' rule).
func (s Spec) Prerelease() bool {
	return strings.ContainsAny(strings.ToLower(s.Version), "abcdefghijklmnopqrstuvwxyz")
}

func (s Spec) validateIndexFields() error {
	if !platformRe.MatchString(s.Platform) {
		return fmt.Errorf("%w: platform %q", ErrInvalid, s.Platform)
	}

	requirements := slices.Concat(s.RequiredRuby, s.RequiredGems)

	for _, d := range s.Dependencies {
		if !dependencyNameRe.MatchString(d.Name) {
			return fmt.Errorf("%w: dependency name %q", ErrInvalid, d.Name)
		}

		requirements = append(requirements, d.Requirements...)
	}

	for _, r := range requirements {
		if !operatorRe.MatchString(r.Op) || !versionRe.MatchString(r.Version) {
			return fmt.Errorf("%w: requirement %q", ErrInvalid, r.Op+" "+r.Version)
		}
	}

	return nil
}

// Service implements gem repositories on top of repo.Service.
type Service struct {
	repos *repository.Service
	log   *slog.Logger

	mu      sync.Mutex
	specs   map[string]Spec
	layouts map[string]indexLayout
}

// NewService returns a Service and registers remote index files as
// metadata, re-fetched after the cache period.
func NewService(repos *repository.Service, log *slog.Logger) *Service {
	repos.RegisterMetadata(func(name string) bool {
		return name == "versions" || strings.HasSuffix(name, "specs.4.8.gz") || strings.HasPrefix(name, "info-")
	})
	repos.RegisterPackageNames(Format, packageNames)

	return &Service{
		repos:   repos,
		log:     log,
		specs:   map[string]Spec{},
		layouts: map[string]indexLayout{},
	}
}

func packageNames(p string) []string {
	if name, ok := strings.CutPrefix(p, "info/"); ok {
		return []string{
			name,
		}
	}

	file := path.Base(p)
	for _, ext := range []string{
		".gem",
		".gemspec.rz",
	} {
		if fullName, ok := strings.CutSuffix(file, ext); ok {
			return repository.NamesBeforeVersion(fullName, "-", versionAndPlatform)
		}
	}

	return nil
}

// ReadSpec reads a .gem's metadata (a tar holding metadata.gz: YAML).
func ReadSpec(r io.Reader) (Spec, error) {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return Spec{}, fmt.Errorf("%w: no metadata.gz", ErrInvalid)
		}

		if err != nil {
			return Spec{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		if hdr.Name != "metadata.gz" {
			continue
		}

		gz, err := gzip.NewReader(io.LimitReader(tr, 16<<20))
		if err != nil {
			return Spec{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		raw, err := io.ReadAll(io.LimitReader(gz, 16<<20))
		if err != nil {
			return Spec{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		return parseSpec(raw)
	}
}

func parseSpec(raw []byte) (Spec, error) {
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return Spec{}, fmt.Errorf("%w: metadata: %w", ErrInvalid, err)
	}

	s := Spec{
		Name:            str(m["name"]),
		Version:         str(dig(m, "version", "version")),
		Platform:        str(m["platform"]),
		Summary:         str(m["summary"]),
		Description:     str(m["description"]),
		Email:           firstStr(m["email"]),
		Homepage:        str(m["homepage"]),
		Authors:         strs(m["authors"]),
		Licenses:        strs(m["licenses"]),
		RequiredRuby:    requirements(m["required_ruby_version"]),
		RequiredGems:    requirements(m["required_rubygems_version"]),
		RubygemsVersion: str(m["rubygems_version"]),
		Metadata:        map[string]string{},
	}
	if s.Platform == "" {
		s.Platform = "ruby"
	}

	if md, ok := m["metadata"].(map[string]any); ok {
		for k, v := range md {
			s.Metadata[k] = str(v)
		}
	}

	deps, _ := m["dependencies"].([]any)
	for _, d := range deps {
		dm, ok := d.(map[string]any)
		if !ok {
			continue
		}

		s.Dependencies = append(s.Dependencies, Dependency{
			Name:         str(dm["name"]),
			Type:         strings.TrimPrefix(str(dm["type"]), ":"),
			Requirements: requirements(dm["requirement"]),
		})
	}

	if !nameRe.MatchString(s.Name) || !versionRe.MatchString(s.Version) {
		return Spec{}, fmt.Errorf("%w: name %q or version %q", ErrInvalid, s.Name, s.Version)
	}

	return s, nil
}

func requirements(v any) []Requirement {
	reqs, _ := dig(v, "requirements").([]any)

	var out []Requirement

	for _, r := range reqs {
		pair, ok := r.([]any)
		if !ok || len(pair) != 2 {
			continue
		}

		out = append(out, Requirement{
			Op:      str(pair[0]),
			Version: str(dig(pair[1], "version")),
		})
	}

	if len(out) == 0 {
		out = []Requirement{
			{
				">=",
				"0",
			},
		}
	}

	return out
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}

		v = m[k]
	}

	return v
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func strs(v any) []string {
	list, _ := v.([]any)

	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, str(x))
	}

	return out
}

func firstStr(v any) string {
	if list, ok := v.([]any); ok {
		if len(list) == 0 {
			return ""
		}

		return str(list[0])
	}

	return str(v)
}

// Push stores a pushed gem.
func (s *Service) Push(ctx context.Context, repoKey string, body []byte, user string) (Spec, error) {
	spec, err := ReadSpec(bytes.NewReader(body))
	if err != nil {
		return Spec{}, err
	}

	if err := spec.validateIndexFields(); err != nil {
		return Spec{}, err
	}

	p := "gems/" + spec.FullName() + ".gem"

	err = s.repos.WithLock(ctx, "gem-push:"+repoKey+"\x00"+p, func() error {
		_, err := s.repos.Stat(ctx, repoKey, p)
		if err == nil {
			return fmt.Errorf("%w: %s", ErrExists, spec.FullName())
		}

		if !errors.Is(err, repository.ErrNotFound) {
			return err
		}

		_, err = s.repos.Deploy(ctx, repository.DeployInput{
			Repository: repoKey,
			Path:       p,
			Body:       bytes.NewReader(body),
			User:       user,
			Props: repository.Properties{
				"gem.name": {
					spec.Name,
				},
				"gem.version": {
					spec.Version,
				},
				"gem.platform": {
					spec.Platform,
				},
			},
		})

		return err
	})

	return spec, err
}

// Locals returns the specs of every gem in r's local members.
func (s *Service) Locals(ctx context.Context, r repository.Repository) ([]Spec, error) {
	var out []Spec

	seen := map[string]bool{}

	for _, m := range s.repos.Flatten(ctx, r, "") {
		if m.Class == "remote" {
			continue
		}

		dir, err := s.repos.Stat(ctx, m.Name, "gems")
		if errors.Is(err, repository.ErrNotFound) {
			continue
		}

		if err != nil {
			return nil, err
		}

		kids, err := s.repos.Children(ctx, dir)
		if err != nil {
			return nil, err
		}

		for _, k := range kids {
			if k.IsFolder() || !strings.HasSuffix(k.Name, ".gem") || seen[k.Name] {
				continue
			}

			spec, err := s.spec(ctx, k)
			if err != nil {
				s.log.WarnContext(ctx, "skipping unreadable gem", "repo", k.Repository, "path", k.Path(), "error", err)
				continue
			}

			seen[k.Name] = true
			spec.Pushed = k.Created

			out = append(out, spec)
		}
	}

	slices.SortFunc(out, func(a, b Spec) int {
		return strings.Compare(a.FullName(), b.FullName())
	})

	return out, nil
}

func (s *Service) spec(ctx context.Context, item repository.Item) (Spec, error) {
	s.mu.Lock()
	spec, ok := s.specs[item.Checksums.SHA256]
	s.mu.Unlock()

	if ok {
		return spec, nil
	}

	rc, err := s.repos.Open(ctx, item, nil)
	if err != nil {
		return Spec{}, err
	}

	defer func() {
		_ = rc.Close()
	}()

	spec, err = ReadSpec(rc)
	if err != nil {
		return Spec{}, err
	}

	if err := spec.validateIndexFields(); err != nil {
		return Spec{}, err
	}

	spec.SHA256 = item.Checksums.SHA256

	s.mu.Lock()
	if len(s.specs) > 50000 {
		clear(s.specs)
	}

	s.specs[item.Checksums.SHA256] = spec
	s.mu.Unlock()

	return spec, nil
}

// Gem finds a .gem file by file name through r's members, fetching it from
// a remote's upstream on a miss.
func (s *Service) Gem(ctx context.Context, r repository.Repository, file string) (repository.Item, error) {
	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, "gems/"+file) {
		it, err := s.repos.Resolve(ctx, m.Name, "gems/"+file)
		switch {
		case err == nil && !it.IsFolder():
			return it, nil
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case err != nil && !errors.Is(err, repository.ErrNotFound):
			return repository.Item{}, err
		}
	}

	if upstreamErr != nil {
		return repository.Item{}, upstreamErr
	}

	return repository.Item{}, ErrNotFound
}

// InfoLine is one version line of a compact index info file:
// "<version>[-<platform>] <deps>|checksum:<sha256>[,ruby:<reqs>]".
func InfoLine(s Spec) string {
	var deps []string

	for _, d := range s.Dependencies {
		if d.Type == "development" {
			continue
		}

		deps = append(deps, d.Name+":"+reqString(d.Requirements))
	}

	line := s.indexVersion() + " " + strings.Join(deps, ",") + "|checksum:" + s.SHA256
	if r := reqString(s.RequiredRuby); r != ">= 0" {
		line += ",ruby:" + r
	}

	if r := reqString(s.RequiredGems); r != ">= 0" {
		line += ",rubygems:" + r
	}

	return line
}

func reqString(reqs []Requirement) string {
	parts := make([]string, 0, len(reqs))
	for _, r := range reqs {
		parts = append(parts, r.Op+" "+r.Version)
	}

	return strings.Join(parts, "&")
}

func inPushOrder(specs []Spec) []Spec {
	return slices.SortedFunc(slices.Values(specs), func(a, b Spec) int {
		return cmp.Or(a.Pushed.Compare(b.Pushed), strings.Compare(a.FullName(), b.FullName()))
	})
}

// Info returns the compact index info file of a gem across r's members:
// local gems' lines, then remote members' upstream lines.
func (s *Service) Info(ctx context.Context, r repository.Repository, name string, locals []Spec) ([]byte, error) {
	pushed := slices.DeleteFunc(slices.Clone(locals), func(spec Spec) bool {
		return spec.Name != name
	})

	info, err := s.gemInfo(ctx, r, name, inPushOrder(pushed))

	return info.text, err
}

type gemInfo struct {
	text         []byte
	fromUpstream bool
}

func (s *Service) gemInfo(ctx context.Context, r repository.Repository, name string, pushed []Spec) (gemInfo, error) {
	var b strings.Builder
	b.WriteString(infoHeader)

	seen := map[string]bool{}
	found, fromUpstream := len(pushed) > 0, false

	for _, spec := range pushed {
		seen[spec.indexVersion()] = true
		b.WriteString(InfoLine(spec) + "\n")
	}

	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, name) {
		if m.Class != "remote" {
			continue
		}

		body, err := s.remoteFile(ctx, m, "info/"+name, "info-"+name)
		if errors.Is(err, repository.ErrUpstream) {
			upstreamErr = err
			continue
		}

		if err != nil {
			continue
		}

		found, fromUpstream = true, true
		restricted := repository.Restricted(ctx, m.Name)

		for line := range strings.SplitSeq(string(body), "\n") {
			key, ok := infoLineVersion(line)
			if !ok {
				continue
			}

			if restricted && !repository.Visible(ctx, m.Name, "gems/"+name+"-"+key+".gem") {
				continue
			}

			if !seen[key] {
				seen[key] = true

				b.WriteString(line + "\n")
			}
		}
	}

	if !found {
		if upstreamErr != nil {
			return gemInfo{}, upstreamErr
		}

		return gemInfo{}, ErrNotFound
	}

	return gemInfo{
		text:         []byte(b.String()),
		fromUpstream: fromUpstream,
	}, nil
}

func infoLineVersion(line string) (string, bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 || line == "---" {
		return "", false
	}

	return fields[0], true
}

// Versions returns the compact index versions file: a line for every local
// gem, in push order, and the upstream file of the first remote member, if any.
func (s *Service) Versions(ctx context.Context, r repository.Repository) (IndexFile, error) {
	locals, err := s.Locals(ctx, r)
	if err != nil {
		return IndexFile{}, err
	}

	lines, err := s.versionLines(ctx, r, locals)
	if err != nil {
		return IndexFile{}, err
	}

	for _, m := range s.repos.Sources(ctx, r) {
		if m.Class != "remote" {
			continue
		}

		item, err := s.remoteItem(ctx, m.Repository, "versions", "versions")
		if err != nil {
			return IndexFile{}, err
		}

		upstream := storedPart(item)

		if repository.Restricted(ctx, m.Name) || m.HidesNames() {
			body, err := s.readItem(ctx, item)
			if err != nil {
				return IndexFile{}, err
			}

			upstream = textPart(visibleVersions(ctx, m, body))
		}

		return s.mergedVersions(ctx, upstream, lines.local, lines.shared)
	}

	header := "created_at: " + r.Created.UTC().Format(time.RFC3339) + "\n" + infoHeader

	return NewIndexFile(slices.Concat([]byte(header), lines.local, lines.shared)), nil
}

type localVersionLines struct {
	local, shared []byte
}

func (s *Service) versionLines(
	ctx context.Context,
	r repository.Repository,
	locals []Spec,
) (localVersionLines, error) {
	pushed := inPushOrder(locals)
	byName := map[string][]Spec{}

	for _, spec := range pushed {
		byName[spec.Name] = append(byName[spec.Name], spec)
	}

	type gemChecksums struct {
		info     gemInfo
		unlisted int
		pushes   hash.Hash
	}

	gems := make(map[string]*gemChecksums, len(byName))

	for name, specs := range byName {
		info, err := s.gemInfo(ctx, r, name, specs)
		if err != nil {
			return localVersionLines{}, err
		}

		pushes := md5.New() //nolint:gosec // compact index cache key
		_, _ = io.WriteString(pushes, infoHeader)

		gems[name] = &gemChecksums{
			info:     info,
			unlisted: len(specs),
			pushes:   pushes,
		}
	}

	var lines localVersionLines

	for _, spec := range pushed {
		gem := gems[spec.Name]
		gem.unlisted--

		_, _ = io.WriteString(gem.pushes, InfoLine(spec)+"\n")

		checksum := gem.pushes.Sum(nil)

		if gem.unlisted == 0 {
			latest := md5.Sum(gem.info.text) //nolint:gosec // compact index cache key
			checksum = latest[:]
		}

		line := spec.Name + " " + spec.indexVersion() + " " + hex.EncodeToString(checksum) + "\n"

		if gem.info.fromUpstream {
			lines.shared = append(lines.shared, line...)
		} else {
			lines.local = append(lines.local, line...)
		}
	}

	return lines, nil
}

func visibleVersions(ctx context.Context, source repository.Source, body []byte) []byte {
	var b strings.Builder

	header := true
	for line := range strings.SplitSeq(string(body), "\n") {
		if header || line == "" {
			b.WriteString(line + "\n")
			header = header && line != "---"

			continue
		}

		f := strings.Fields(line)
		if len(f) != 3 || source.Hides(f[0]) {
			continue
		}

		var kept []string

		for v := range strings.SplitSeq(f[1], ",") {
			if repository.Visible(ctx, source.Name, "gems/"+f[0]+"-"+strings.TrimPrefix(v, "-")+".gem") {
				kept = append(kept, v)
			}
		}

		if len(kept) > 0 {
			b.WriteString(f[0] + " " + strings.Join(kept, ",") + " " + f[2] + "\n")
		}
	}

	return []byte(strings.TrimSuffix(b.String(), "\n") + "\n")
}

func (s *Service) remoteItem(
	ctx context.Context,
	r repository.Repository,
	p, cachePath string,
) (repository.Item, error) {
	base := strings.TrimSuffix(s.repos.UpstreamOf(r).URL, "/")

	return s.repos.ResolveURL(ctx, r, base+"/"+p, ".gems/"+cachePath)
}

func (s *Service) openRemoteFile(
	ctx context.Context,
	r repository.Repository,
	p, cachePath string,
) (io.ReadCloser, error) {
	item, err := s.remoteItem(ctx, r, p, cachePath)
	if err != nil {
		return nil, err
	}

	return s.repos.Open(ctx, item, nil)
}

func (s *Service) remoteFile(ctx context.Context, r repository.Repository, p, cachePath string) ([]byte, error) {
	item, err := s.remoteItem(ctx, r, p, cachePath)
	if err != nil {
		return nil, err
	}

	return s.readItem(ctx, item)
}

func (s *Service) readItem(ctx context.Context, item repository.Item) ([]byte, error) {
	rc, err := s.repos.Open(ctx, item, nil)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = rc.Close()
	}()

	return io.ReadAll(io.LimitReader(rc, 64<<20))
}

// RemoteQuickSpec fetches a quick gemspec for a gem not stored locally.
func (s *Service) RemoteQuickSpec(ctx context.Context, r repository.Repository, file string) ([]byte, error) {
	var upstreamErr error

	for _, m := range s.repos.Flatten(ctx, r, "quick/Marshal.4.8/"+file) {
		if m.Class != "remote" {
			continue
		}

		body, err := s.remoteFile(ctx, m, "quick/Marshal.4.8/"+file, "quick-"+file)
		if err == nil {
			return body, nil
		}

		if errors.Is(err, repository.ErrUpstream) {
			upstreamErr = err
		}
	}

	if upstreamErr != nil {
		return nil, upstreamErr
	}

	return nil, ErrNotFound
}

func gemVersion(v string) UserMarshal {
	return UserMarshal{
		Class: "Gem::Version",
		Data: []any{
			v,
		},
	}
}

func gemRequirement(reqs []Requirement) UserMarshal {
	list := make([]any, 0, len(reqs))
	for _, r := range reqs {
		list = append(list, []any{
			r.Op,
			gemVersion(r.Version),
		})
	}

	return UserMarshal{
		Class: "Gem::Requirement",
		Data: []any{
			list,
		},
	}
}

// SpecsIndex is specs.4.8 (Marshal of [[name, Gem::Version, platform]]),
// gzipped, for the given specs.
func SpecsIndex(specs []Spec) ([]byte, error) {
	return gzipped(Marshal(specsEntries(specs)))
}

const maxSpecsIndexBytes = 512 << 20

// ErrInvalidIndex is returned for an upstream specs index that is not a Marshal array.
var ErrInvalidIndex = errors.New("gems: invalid specs index")

// SpecsIndexAfter returns the gzipped specs index upstream (as a remote's
// upstream serves it) with entries for specs after its own; it checks the
// start of upstream and reads the rest as the result is written.
func SpecsIndexAfter(upstream io.Reader, specs []Spec) (io.WriterTo, error) {
	if len(specs) == 0 {
		return verbatim{
			r: upstream,
		}, nil
	}

	entries, count, err := specsIndexEntries(upstream)
	if err != nil {
		return nil, err
	}

	return &specsIndexStream{
		entries: entries,
		count:   count,
		specs:   specs,
	}, nil
}

func specsIndexEntries(upstream io.Reader) (entries *bufio.Reader, count int, err error) {
	zr, err := gzip.NewReader(upstream)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrInvalidIndex, err)
	}

	raw := bufio.NewReader(io.LimitReader(zr, maxSpecsIndexBytes+1))
	head, _ := raw.Peek(8)

	start, ok := bytes.CutPrefix(head, []byte{
		4,
		8,
		'[',
	})
	if !ok {
		return nil, 0, fmt.Errorf("%w: not an array", ErrInvalidIndex)
	}

	count, rest, err := readInt(start)
	if err != nil || count < 0 {
		return nil, 0, fmt.Errorf("%w: entry count", ErrInvalidIndex)
	}

	if _, err := raw.Discard(len(head) - len(rest)); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrInvalidIndex, err)
	}

	return raw, count, nil
}

type verbatim struct {
	r io.Reader
}

func (v verbatim) WriteTo(w io.Writer) (int64, error) { return io.Copy(w, v.r) }

type specsIndexStream struct {
	entries io.Reader
	count   int
	specs   []Spec
}

func (s *specsIndexStream) WriteTo(w io.Writer) (int64, error) {
	out := &countingWriter{
		w: w,
	}
	zw := gzip.NewWriter(out)

	counter := &encoder{}
	counter.int(s.count + len(s.specs))

	if _, err := zw.Write(append([]byte{
		4,
		8,
		'[',
	}, counter.buf.Bytes()...)); err != nil {
		return out.n, err
	}

	copied, err := io.Copy(zw, s.entries)
	if err != nil {
		return out.n, fmt.Errorf("%w: %w", ErrInvalidIndex, err)
	}

	if copied > maxSpecsIndexBytes {
		return out.n, fmt.Errorf("%w: too large", ErrInvalidIndex)
	}

	if _, err := zw.Write(marshalAppended(specsEntries(s.specs))); err != nil {
		return out.n, err
	}

	err = zw.Close()

	return out.n, err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)

	return n, err
}

func specsEntries(specs []Spec) []any {
	list := make([]any, 0, len(specs))
	for _, s := range specs {
		list = append(list, []any{
			s.Name,
			gemVersion(s.Version),
			s.Platform,
		})
	}

	return list
}

func gzipped(raw []byte) ([]byte, error) {
	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// UpstreamSpecs is a specs index file of a remote member, without the gems the member hides.
type UpstreamSpecs struct {
	io.ReadCloser

	hides func(name string) bool
	kept  int
}

// With returns the gzipped index with entries for specs after the upstream's.
func (u *UpstreamSpecs) With(specs []Spec) (io.WriterTo, error) {
	if u.hides == nil {
		return SpecsIndexAfter(u, specs)
	}

	entries, count, err := specsIndexEntries(u)
	if err != nil {
		return nil, err
	}

	return &specsIndexStream{
		entries: newKeptEntries(entries, count, u.hides),
		count:   u.kept,
		specs:   specs,
	}, nil
}

// RemoteSpecsIndex opens a specs index file as r's first remote member's upstream serves it, or returns false when r
// has no remote member or the caller may not see all of the remote.
func (s *Service) RemoteSpecsIndex(
	ctx context.Context,
	r repository.Repository,
	file string,
) (*UpstreamSpecs, bool, error) {
	for _, m := range s.repos.Sources(ctx, r) {
		if m.Class != "remote" {
			continue
		}

		if repository.Restricted(ctx, m.Name) {
			return nil, false, nil
		}

		specs := &UpstreamSpecs{}

		if m.HidesNames() {
			kept, err := s.countKept(ctx, m, file)
			if err != nil {
				return nil, false, err
			}

			specs.hides, specs.kept = m.Hides, kept
		}

		body, err := s.openRemoteFile(ctx, m.Repository, file, file)
		if err != nil {
			return nil, false, err
		}

		specs.ReadCloser = body

		return specs, true, nil
	}

	return nil, false, nil
}

func (s *Service) countKept(ctx context.Context, m repository.Source, file string) (int, error) {
	body, err := s.openRemoteFile(ctx, m.Repository, file, file)
	if err != nil {
		return 0, err
	}

	defer func() {
		_ = body.Close()
	}()

	entries, count, err := specsIndexEntries(body)
	if err != nil {
		return 0, err
	}

	return newKeptEntries(entries, count, m.Hides).count()
}

// QuickSpec is quick/Marshal.4.8/<full name>.gemspec.rz: a zlib-deflated
// Marshal of the Gem::Specification, in the field order of
// Gem::Specification#_dump.
func QuickSpec(s Spec) ([]byte, error) {
	deps := make([]any, 0, len(s.Dependencies))
	for _, d := range s.Dependencies {
		req := gemRequirement(d.Requirements)

		typ := d.Type
		if typ == "" {
			typ = "runtime"
		}

		deps = append(deps, Object{
			Class: "Gem::Dependency",
			Ivars: []Ivar{
				{
					"@name",
					d.Name,
				},
				{
					"@requirement",
					req,
				},
				{
					"@type",
					Symbol(typ),
				},
				{
					"@prerelease",
					false,
				},
				{
					"@version_requirements",
					req,
				},
			},
		})
	}

	rgVersion := s.RubygemsVersion
	if rgVersion == "" {
		rgVersion = "3.4.0"
	}

	fields := []any{
		rgVersion,
		4,
		s.Name,
		gemVersion(s.Version),
		nil,
		s.Summary,
		gemRequirement(s.RequiredRuby),
		gemRequirement(s.RequiredGems),
		s.Platform,
		deps,
		"",
		s.Email,
		s.Authors,
		s.Description,
		s.Homepage,
		true,
		s.Platform,
		s.Licenses,
		s.Metadata,
	}

	var buf bytes.Buffer

	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(Marshal(UserDefined{
		Class: "Gem::Specification",
		Data:  Marshal(fields),
	})); err != nil {
		return nil, err
	}

	if err := zw.Close(); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// Dependencies is the dependency API's answer (Marshal of an array of
// hashes) for the named gems among specs.
func Dependencies(specs []Spec, names []string) []byte {
	var out []any

	for _, s := range specs {
		if !slices.Contains(names, s.Name) {
			continue
		}

		var deps []any

		for _, d := range s.Dependencies {
			if d.Type != "development" {
				deps = append(deps, []any{
					d.Name,
					reqString(d.Requirements),
				})
			}
		}

		if deps == nil {
			deps = []any{}
		}

		out = append(out, Hash{
			{
				Symbol("name"),
				s.Name,
			},
			{
				Symbol("number"),
				s.Version,
			},
			{
				Symbol("platform"),
				s.Platform,
			},
			{
				Symbol("dependencies"),
				deps,
			},
		})
	}

	if out == nil {
		out = []any{}
	}

	return Marshal(out)
}
