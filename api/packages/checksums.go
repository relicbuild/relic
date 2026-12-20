package packages

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"relic/internal/access/auth"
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

// checksum is what answers a request for a checksum file.
type checksum struct {
	// file is the checksum file itself, when an upstream's is served.
	file repository.Item
	// source is the repository whose file at base the checksum describes,
	// when Relic calculates it.
	source string
}

// findChecksum finds the checksum file t of base in r. It belongs to the file
// that r serves at base: in a virtual repository, the one of the first member
// that has it. An upstream may replace a mutable file, so only the stored one's
// checksums match it. A file that is not stored is downloaded only when its
// upstream publishes no checksum.
func (h *Handler) findChecksum(ctx context.Context, r repository.Repository, t Target, base string) (checksum, error) {
	if r.Class == repository.ClassLocal {
		return checksum{
			source: r.Name,
		}, nil
	}

	mutable := maven.IsMavenType(r.Format) && maven.IsMutable(base)

	var upstreamErr error

	for _, member := range h.repos.Flatten(ctx, r, base) {
		remote := member.Class == repository.ClassRemote
		if !remote || mutable {
			_, err := h.repos.Stat(ctx, member.Name, base)
			if err == nil {
				return checksum{
					source: member.Name,
				}, nil
			}

			if !errors.Is(err, repository.ErrNotFound) {
				return checksum{}, err
			}
		}

		if !remote {
			continue
		}

		file, err := h.repos.Resolve(ctx, member.Name, t.Path)

		switch {
		case err == nil:
			return checksum{
				file: file,
			}, nil
		case errors.Is(err, repository.ErrNotFound):
			return checksum{
				source: r.Name,
			}, nil
		case !errors.Is(err, repository.ErrUpstream):
			return checksum{}, err
		}

		upstreamErr = err
	}

	return checksum{}, upstreamErr
}

// checksumFile answers t with the checksum of the file it belongs to, as
// source has it.
func (h *Handler) checksumFile(w http.ResponseWriter, r *http.Request, t Target, source string) bool {
	base, get, ok := checksumOf(t.Path)
	if !ok {
		return false
	}

	if !h.RequireRepo(w, r, RepoCheck{
		t.Repo,
		base,
		auth.ActionRead,
	}) {
		return true
	}

	item, err := h.repos.Resolve(r.Context(), source, base)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		h.writeError(w, r, err)
		return true
	}

	if err != nil || item.IsFolder() {
		return false
	}

	if item.Repository != t.Repo && !h.RequireRepo(w, r, RepoCheck{
		item.Repository,
		item.Path(),
		auth.ActionRead,
	}) {
		return true
	}

	sum := get(item.Checksums)

	w.Header().Set("Content-Type", "application/x-checksum")
	w.Header().Set("Content-Length", strconv.Itoa(len(sum)))
	w.WriteHeader(http.StatusOK)

	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, sum)
	}

	return true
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
	body, err := h.maven.MergedMetadata(r.Context(), t.Repo, base)
	if err != nil {
		h.writeError(w, r, err)
		return
	}

	writeBody(w, r, "text/plain; charset=utf-8", []byte(get(repository.ChecksumsOf(body))))
}
