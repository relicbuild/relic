package repository

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Source is a repository another one resolves from, with the virtual repositories between them.
type Source struct {
	Repository

	virtuals []Repository
}

// Hides reports whether s is a remote repository and a virtual repository above it keeps name, a package name or a
// path, to its local members.
func (s Source) Hides(name string) bool {
	return s.Class == ClassRemote && slices.ContainsFunc(s.virtuals, func(r Repository) bool {
		return r.LocalOnly(name)
	})
}

// HidesNames reports whether Hides holds for any name.
func (s Source) HidesNames() bool {
	return s.Class == ClassRemote && slices.ContainsFunc(s.virtuals, func(r Repository) bool {
		return r.Config.Virtual != nil && len(r.Config.Virtual.LocalOnlyPatterns) > 0
	})
}

// Key identifies s and the names it hides, for caches of indexes built from it.
func (s Source) Key() string {
	var key strings.Builder

	key.WriteString(s.Name)

	for _, r := range s.virtuals {
		if r.Config.Virtual != nil {
			_, _ = fmt.Fprintf(&key, "\x00%q", r.Config.Virtual.LocalOnlyPatterns)
		}
	}

	return key.String()
}

// SourcesKey identifies sources in their order, for caches of indexes built from them.
func SourcesKey(sources []Source) string {
	keys := make([]string, 0, len(sources))
	for _, s := range sources {
		keys = append(keys, s.Key())
	}

	return strings.Join(keys, "\x01")
}

// Sources lists the repositories r resolves from, in order: r itself, or a virtual repository's members with nested
// virtual repositories expanded. Indexes that merge many packages leave out those a source hides.
func (s *Service) Sources(ctx context.Context, r Repository) []Source {
	return s.sources(ctx, r, nil)
}

func (s *Service) sources(ctx context.Context, r Repository, virtuals []Repository) []Source {
	if r.Class != ClassVirtual {
		return []Source{
			{
				Repository: r,
				virtuals:   virtuals,
			},
		}
	}

	if len(virtuals) >= MaxVirtualDepth {
		s.log.WarnContext(
			ctx,
			"virtual repository nesting is too deep to resolve",
			"repository",
			r.Name,
			"limit",
			MaxVirtualDepth,
		)

		return nil
	}

	above := append(slices.Clone(virtuals), r)

	var out []Source

	for _, key := range r.Members() {
		if m, err := s.GetRepository(ctx, key); err == nil {
			out = append(out, s.sources(ctx, m, above)...)
		}
	}

	return out
}

// Flatten lists the repositories that may answer for name, a package name or a path ("" for none), in order and each
// once: the Sources of r that do not hide it.
func (s *Service) Flatten(ctx context.Context, r Repository, name string) []Repository {
	names := s.namesIn(r.Format, name)
	seen := map[string]bool{}

	var out []Repository

	for _, source := range s.Sources(ctx, r) {
		if seen[source.Name] || slices.ContainsFunc(names, source.Hides) {
			continue
		}

		seen[source.Name] = true

		out = append(out, source.Repository)
	}

	return out
}

// RegisterPackageNames sets how the files of format name their package: packageNames returns the names a path may
// stand for, or none.
func (s *Service) RegisterPackageNames(format Format, packageNames func(path string) []string) {
	if s.packageNames == nil {
		s.packageNames = map[Format]func(path string) []string{}
	}

	s.packageNames[format] = packageNames
}

// NamesBeforeVersion returns the names a file name without its extension may start with: what precedes each separator
// that a match of version follows.
func NamesBeforeVersion(base, separator string, version *regexp.Regexp) []string {
	var names []string

	for i := range base {
		if rest, ok := strings.CutPrefix(base[i:], separator); ok && i > 0 && version.MatchString(rest) {
			names = append(names, base[:i])
		}
	}

	return names
}

func (s *Service) namesIn(format Format, name string) []string {
	if packageNames := s.packageNames[format]; packageNames != nil {
		if names := packageNames(name); len(names) > 0 {
			return names
		}
	}

	return []string{
		name,
	}
}

func (s *Service) localOnly(r Repository, path string) bool {
	return slices.ContainsFunc(s.namesIn(r.Format, path), r.LocalOnly)
}
