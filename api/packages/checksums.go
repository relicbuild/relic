package packages

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"relic/internal/access/auth"
	"relic/internal/artifacts/formats/helm"
	"relic/internal/artifacts/formats/maven"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/httperror"
)

var checksumKinds = map[string]func(repository.Checksums) string{
	".sha1": func(c repository.Checksums) string {
		return c.SHA1
	},
	".md5": func(c repository.Checksums) string {
		return c.MD5
	},
	".sha256": func(c repository.Checksums) string {
		return c.SHA256
	},
}

func checksumOf(p string) (base string, get func(repository.Checksums) string, ok bool) {
	for suffix, get := range checksumKinds {
		if b, found := strings.CutSuffix(p, suffix); found {
			return b, get, true
		}
	}

	return "", nil, false
}

// IsChecksumName reports whether p names a checksum file (.sha1, .md5, …).
func IsChecksumName(p string) bool {
	_, _, ok := checksumOf(p)
	return ok
}

// checksum answers a request for a checksum file. One of its items is set.
type checksum struct {
	// file is a checksum file that a member has.
	file repository.Item
	// subject is the file whose checksum Relic calculates.
	subject repository.Item
}

// findChecksum finds the checksum file t of base in r. It belongs to the file
// that r serves at base, so the first member that has that file decides, and a
// member that has only the checksum file comes in its turn. An upstream may
// replace a mutable file, so only the stored one's checksums match it. A file
// that is not stored is downloaded only when its upstream publishes no
// checksum. When base is not readable, only a checksum file that a local
// member has without its base is found.
func (h *Handler) findChecksum(
	ctx context.Context,
	r repository.Repository,
	t Target,
	base string,
	readable bool,
) (checksum, error) {
	var upstreamErr error

	for _, member := range h.repos.Flatten(ctx, r, base) {
		var (
			found checksum
			err   error
		)

		switch {
		case member.Class != repository.ClassRemote:
			found, err = h.localChecksum(ctx, member, t, base)
			if found.subject.Name != "" && !readable {
				err = repository.ErrNotFound
			}
		case readable:
			found, err = h.remoteChecksum(ctx, member, t, base)
		default:
			continue
		}

		switch {
		case err == nil:
			return found, nil
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case !errors.Is(err, repository.ErrNotFound):
			return checksum{}, err
		}
	}

	if upstreamErr != nil {
		return checksum{}, upstreamErr
	}

	return checksum{}, repository.ErrNotFound
}

func (h *Handler) localChecksum(
	ctx context.Context,
	member repository.Repository,
	t Target,
	base string,
) (checksum, error) {
	subject, err := h.storedFile(ctx, member, base)
	if err == nil {
		return checksum{
			subject: subject,
		}, nil
	}

	if !errors.Is(err, repository.ErrNotFound) {
		return checksum{}, err
	}

	// A folder may be named like a checksum file.
	file, err := h.repos.Stat(ctx, member.Name, t.Path)

	return checksum{
		file: file,
	}, err
}

func (h *Handler) remoteChecksum(
	ctx context.Context,
	member repository.Repository,
	t Target,
	base string,
) (checksum, error) {
	_, storedErr := h.storedFile(ctx, member, base)
	if storedErr != nil && !errors.Is(storedErr, repository.ErrNotFound) {
		return checksum{}, storedErr
	}

	stored := storedErr == nil

	if !stored || !h.repos.IsMetadata(member.Format, base) {
		file, err := h.repos.Resolve(ctx, member.Name, t.Path)
		if err == nil {
			return checksum{
				file: file,
			}, nil
		}

		// An upstream that is in trouble would fail for base too.
		if errors.Is(err, repository.ErrUnavailable) && !stored {
			return checksum{}, err
		}

		if !errors.Is(err, repository.ErrNotFound) && !errors.Is(err, repository.ErrUpstream) {
			return checksum{}, err
		}
	}

	subject, err := h.repos.Resolve(ctx, member.Name, base)
	if err == nil && subject.IsFolder() {
		err = repository.ErrNotFound
	}

	return checksum{
		subject: subject,
	}, err
}

func (h *Handler) storedFile(ctx context.Context, r repository.Repository, p string) (repository.Item, error) {
	item, err := h.repos.Stat(ctx, r.Name, p)
	if err == nil && item.IsFolder() {
		return repository.Item{}, repository.ErrNotFound
	}

	return item, err
}

// serveChecksum answers t, the checksum file of base in rp. It reports false
// when there is none.
func (h *Handler) serveChecksum(
	w http.ResponseWriter,
	r *http.Request,
	m Mount,
	t Target,
	rp repository.Repository,
) bool {
	base, get, _ := checksumOf(t.Path)
	if base == helm.IndexFile && rp.Format == helm.Format {
		// Relic rewrites the index, so no stored checksum matches it.
		return false
	}

	readable, err := h.CanRepo(r, t.Repo, base, auth.ActionRead)
	if err != nil {
		h.writeError(w, r, err)
		return true
	}

	found, err := h.findChecksum(r.Context(), rp, t, base, readable)

	switch {
	case errors.Is(err, repository.ErrNotFound) && readable:
		return false
	case errors.Is(err, repository.ErrNotFound):
		h.refuse(w, r, RepoCheck{
			t.Repo,
			base,
			auth.ActionRead,
		})

		return true
	case err != nil:
		h.writeError(w, r, err)
		return true
	}

	if found.file.Name != "" {
		if h.RequireRepo(w, r, RepoCheck{
			found.file.Repository,
			found.file.Path(),
			auth.ActionRead,
		}) {
			h.serveItem(w, r, m, found.file)
		}

		return true
	}

	if h.RequireRepo(w, r, RepoCheck{
		found.subject.Repository,
		base,
		auth.ActionRead,
	}) {
		writeChecksum(w, r, get(found.subject.Checksums))
	}

	return true
}

func writeChecksum(w http.ResponseWriter, r *http.Request, sum string) {
	w.Header().Set("Content-Type", "application/x-checksum")
	w.Header().Set("Content-Length", strconv.Itoa(len(sum)))
	w.WriteHeader(http.StatusOK)

	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, sum) //nolint:gosec // a checksum, served as application/x-checksum
	}
}

// VerifyChecksumUpload handles a checksum file PUT for an existing
// artifact: the first whitespace-separated token must match.
func (h *Handler) VerifyChecksumUpload(w http.ResponseWriter, r *http.Request, t Target) (ok, handled bool) {
	base, get, _ := checksumOf(t.Path)
	if strings.HasSuffix(base, "/"+maven.MetadataFile) || base == maven.MetadataFile {
		// The server recalculates Maven metadata, so the client's checksum
		// never matches; accept and ignore it.
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 1024))
		return true, true
	}

	item, err := h.repos.Stat(r.Context(), t.Repo, base)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		h.writeError(w, r, err)
		return false, true
	}

	if err != nil || item.IsFolder() {
		return false, false
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil {
		h.writeError(w, r, err)
		return false, true
	}

	fields := strings.Fields(string(body))
	if len(fields) == 0 || !strings.EqualFold(fields[0], get(item.Checksums)) {
		httperror.Write(w, r, http.StatusConflict, "Checksum error: the uploaded checksum does not match "+base)
		return false, true
	}

	return true, true
}

func (h *Handler) mergedMetadata(w http.ResponseWriter, r *http.Request, t Target) {
	body, err := h.maven.MergedMetadata(r.Context(), t.Repo, t.Path)
	if err != nil {
		h.writeError(w, r, err)
		return
	}

	sums := repository.ChecksumsOf(body)
	w.Header().Set("X-Checksum-Sha1", sums.SHA1)
	w.Header().Set("X-Checksum-Md5", sums.MD5)
	w.Header().Set("X-Checksum-Sha256", sums.SHA256)
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)

	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (h *Handler) mergedMetadataChecksum(
	w http.ResponseWriter,
	r *http.Request,
	t Target,
	base string,
	get func(repository.Checksums) string,
) {
	if !h.RequireRepo(w, r, RepoCheck{
		t.Repo,
		base,
		auth.ActionRead,
	}) {
		return
	}

	body, err := h.maven.MergedMetadata(r.Context(), t.Repo, base)
	if err != nil {
		h.writeError(w, r, err)
		return
	}

	writeBody(w, r, "text/plain; charset=utf-8", []byte(get(repository.ChecksumsOf(body))))
}
