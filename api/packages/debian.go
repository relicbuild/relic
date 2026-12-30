package packages

import (
	"bytes"
	"net/http"
	"strings"

	"relic/internal/artifacts/formats/debian"
	"relic/internal/artifacts/repository"
)

var gzipMagic = []byte{
	0x1f,
	0x8b,
}

func (h *Handler) debianIndex(w http.ResponseWriter, r *http.Request, t Target) bool {
	rest, ok := strings.CutPrefix(t.Path, "dists/")
	if h.debian == nil || !ok {
		return false
	}

	rp, err := h.repos.GetRepository(r.Context(), t.Repo)
	if err != nil || rp.Format != debian.Format || rp.Class == "remote" {
		return false
	}

	dist, file, _ := strings.Cut(rest, "/")

	body, err := h.debianFile(r, rp, dist, file)
	if err != nil {
		h.writeError(w, r, err)
		return true
	}

	contentType := "text/plain; charset=utf-8"
	if bytes.HasPrefix(body, gzipMagic) {
		contentType = "application/gzip"
	}

	w.Header().Set("Content-Type", contentType)

	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}

	return true
}

func (h *Handler) debianFile(r *http.Request, rp repository.Repository, dist, file string) ([]byte, error) {
	switch {
	case file == "Release":
		return h.debian.Release(r.Context(), rp, dist)
	case file == "InRelease", file == "Release.gpg":
		release, err := h.debian.Release(r.Context(), rp, dist)
		if err != nil {
			return nil, err
		}

		return h.debian.Sign(r.Context(), rp, release, file == "Release.gpg")
	case debian.IsByHash(file):
		return h.debian.ListByHash(r.Context(), rp, dist, file)
	}

	d, err := h.debian.Distribution(r.Context(), rp, dist)
	if err != nil {
		return nil, err
	}

	body, found := d.Files[file]
	if !found {
		return nil, repository.ErrNotFound
	}

	return body, nil
}
