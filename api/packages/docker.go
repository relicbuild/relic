package packages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"uuid"

	"relic/internal/access/auth"
	"relic/internal/artifacts/formats/docker"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/objectstore"
)

type dockerReq struct {
	mount      Mount
	base       string
	repo       string
	repoInBase bool
	image      string
	op         string
	arg        string
}

func (h *Handler) dockerV2(w http.ResponseWriter, r *http.Request, m Mount) {
	rest := strings.TrimPrefix(r.URL.Path, m.Prefix)
	h.ServeRegistry(w, r, m, m.Prefix, "", rest)
}

// ServeRegistry serves the registry API path rest (below "v2/") at base,
// the URL prefix up to and including "v2/".
func (h *Handler) ServeRegistry(w http.ResponseWriter, r *http.Request, m Mount, base, repoKey, rest string) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")

	switch rest {
	case "":
		if auth.FromContext(r.Context()).Anonymous() {
			dockerChallenge(w)
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{})

		return
	case "_catalog":
		h.dockerCatalog(w, r, base, repoKey)
		return
	}

	req, ok := parseDockerPath(rest)
	if !ok {
		RegistryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
		return
	}

	req.mount = m
	if repoKey != "" {
		req.image = strings.TrimSuffix(req.repo+"/"+req.image, "/")
		req.repo, req.base, req.repoInBase = repoKey, base, true
	} else {
		req.base = base + req.repo + "/"
	}

	if !docker.ValidImage(req.image) {
		RegistryError(w, http.StatusBadRequest, "NAME_INVALID", "invalid repository name")
		return
	}

	rp, err := h.KnownRepository(r, req.repo)
	if err != nil && !errors.Is(err, repository.ErrRepositoryNotFound) {
		h.writeError(w, r, err)
		return
	}

	if err != nil || !docker.Serves(rp.Format) {
		if auth.FromContext(r.Context()).Anonymous() {
			dockerChallenge(w)
			return
		}

		RegistryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")

		return
	}

	if m.RegistryHeaders != nil {
		m.RegistryHeaders(w.Header(), req.repo)
	}

	switch req.op {
	case "manifests":
		h.dockerManifest(w, r, req, rp)
	case "blobs":
		h.dockerBlob(w, r, req, rp)
	case "uploads":
		h.dockerUpload(w, r, req)
	case "tags":
		h.dockerTags(w, r, req, rp)
	case "referrers":
		h.dockerReferrers(w, r, req, rp)
	}
}

func (h *Handler) dockerReferrers(w http.ResponseWriter, r *http.Request, req dockerReq, rp repository.Repository) {
	if r.Method != http.MethodGet {
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
		return
	}

	if _, ok := docker.ParseDigest(req.arg); !ok {
		RegistryError(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest")
		return
	}

	if !h.dockerAllowed(w, r, req.repo, req.image, auth.ActionRead) {
		return
	}

	artifactType := r.URL.Query().Get("artifactType")

	var manifests []docker.Referrer

	for _, member := range h.repos.Flatten(r.Context(), rp, req.image) {
		found, err := h.docker.Referrers(r.Context(), member.Name, req.image, req.arg, artifactType)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		manifests = append(manifests, found...)
	}

	if manifests == nil {
		manifests = []docker.Referrer{}
	}

	if artifactType != "" {
		w.Header().Set("OCI-Filters-Applied", "artifactType")
	}

	body, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests":     manifests,
	})
	if err != nil {
		h.dockerFail(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
	_, _ = w.Write(body)
}

func parseDockerPath(rest string) (dockerReq, bool) {
	for _, op := range []struct {
		sep, name string
	}{
		{
			"/blobs/uploads/",
			"uploads",
		},
		{
			"/referrers/",
			"referrers",
		},
		{
			"/manifests/",
			"manifests",
		},
		{
			"/blobs/",
			"blobs",
		},
	} {
		if i := strings.LastIndex(rest, op.sep); i > 0 {
			name, arg := rest[:i], rest[i+len(op.sep):]
			if op.name != "uploads" && (arg == "" || strings.Contains(arg, "/")) {
				continue
			}

			repoKey, image, _ := strings.Cut(name, "/")

			return dockerReq{
				repo:  repoKey,
				image: image,
				op:    op.name,
				arg:   arg,
			}, true
		}
	}

	if name, ok := strings.CutSuffix(rest, "/tags/list"); ok {
		repoKey, image, _ := strings.Cut(name, "/")

		return dockerReq{
			repo:  repoKey,
			image: image,
			op:    "tags",
		}, true
	}

	return dockerReq{}, false
}

func (h *Handler) dockerAllowed(w http.ResponseWriter, r *http.Request, repoKey, path string, a auth.Action) bool {
	ok, err := h.CanRepo(r, repoKey, path, a)
	if err != nil {
		h.writeError(w, r, err)
		return false
	}

	if ok {
		return true
	}

	if auth.FromContext(r.Context()).Anonymous() {
		dockerChallenge(w)
		return false
	}

	usable, err := h.usable(r, repoKey)
	if err != nil {
		h.writeError(w, r, err)
		return false
	}

	if !usable {
		RegistryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
		return false
	}

	RegistryError(w, http.StatusForbidden, "DENIED", "requested access to the resource is denied")

	return false
}

func firstFound[T any](
	ctx context.Context,
	members []repository.Repository,
	unknown error,
	find func(context.Context, repository.Repository) (T, error),
) (T, error) {
	var (
		zero        T
		upstreamErr error
	)

	for _, m := range members {
		v, err := find(ctx, m)
		switch {
		case err == nil:
			return v, nil
		case errors.Is(err, repository.ErrUpstream):
			upstreamErr = err
		case !errors.Is(err, unknown):
			return zero, err
		}
	}

	if upstreamErr != nil {
		return zero, upstreamErr
	}

	return zero, unknown
}

func (h *Handler) dockerManifest(w http.ResponseWriter, r *http.Request, req dockerReq, rp repository.Repository) {
	ref := req.arg
	if _, isDigest := docker.ParseDigest(ref); !isDigest && !docker.ValidTag(ref) {
		// A reference that cannot name a manifest names none that exists;
		// only a push of one is invalid.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			RegistryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown")
			return
		}

		RegistryError(w, http.StatusBadRequest, "TAG_INVALID", "manifest tag did not match URI")

		return
	}

	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if !h.dockerAllowed(w, r, req.repo, req.image+"/"+ref, auth.ActionRead) {
			return
		}

		m, err := firstFound(
			r.Context(),
			h.repos.Flatten(r.Context(), rp, req.image),
			docker.ErrManifestUnknown,
			func(ctx context.Context, member repository.Repository) (docker.Manifest, error) {
				return h.docker.Manifest(ctx, member, req.image, ref)
			},
		)
		if err == nil {
			var servable bool
			if servable, err = h.CanServe(r, m.Item); err == nil && !servable {
				err = docker.ErrManifestUnknown
			}
		}

		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		if !h.allowImage(w, r, m.Item) {
			return
		}

		w.Header().Set("Content-Type", m.MediaType)
		w.Header().Set("Docker-Content-Digest", m.Digest)
		w.Header().Set("Content-Length", strconv.FormatInt(m.Item.Size, 10))
		w.Header().Set("Etag", `"`+m.Digest+`"`)

		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}

		h.dockerStream(w, r, m.Item)
	case http.MethodPut:
		target, err := h.repos.DeployTarget(r.Context(), req.repo)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		if !h.dockerAllowed(w, r, target, req.image+"/"+ref, auth.ActionWrite) {
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, docker.MaxManifestBytes+1))
		if err != nil {
			RegistryError(w, http.StatusBadRequest, "MANIFEST_INVALID", "manifest invalid")
			return
		}

		if len(body) > docker.MaxManifestBytes {
			RegistryError(w, http.StatusRequestEntityTooLarge, "SIZE_INVALID", "manifest too large")
			return
		}

		var from []repository.Repository

		if target != req.repo {
			if ok, err := h.CanRepo(r, req.repo, req.image, auth.ActionRead); err == nil && ok {
				from = h.repos.Flatten(r.Context(), rp, req.image)
			}
		}

		permits, err := h.RepositoryPermits(r, target)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		digest, err := h.docker.PutManifest(r.Context(), docker.PushInput{
			Repository:  target,
			Image:       req.image,
			Reference:   ref,
			ContentType: r.Header.Get("Content-Type"),
			Manifest:    body,
			User:        auth.FromContext(r.Context()).Name(),
			CanRead: func(it repository.Item) bool {
				servable, err := h.CanServe(r, it)
				return err == nil && servable
			},
			Permits:     permits,
			BlobSources: from,
		})
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		var subject struct {
			Subject *struct {
				Digest string `json:"digest"`
			} `json:"subject"`
		}
		if json.Unmarshal(body, &subject) == nil && subject.Subject != nil {
			w.Header().Set("OCI-Subject", subject.Subject.Digest)
		}

		w.Header().Set("Location", req.base+req.image+"/manifests/"+digest)
		w.Header().Set("Docker-Content-Digest", digest)
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		target, err := h.repos.DeployTarget(r.Context(), req.repo)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		if !h.dockerAllowed(w, r, target, req.image+"/"+ref, auth.ActionDelete) {
			return
		}

		user := auth.FromContext(r.Context()).Name()
		if err := h.docker.DeleteManifest(r.Context(), target, req.image, ref, user); err != nil {
			h.dockerFail(w, r, err)
			return
		}

		w.WriteHeader(http.StatusAccepted)
	default:
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
	}
}

func (h *Handler) dockerBlob(w http.ResponseWriter, r *http.Request, req dockerReq, rp repository.Repository) {
	hexDigest, ok := docker.ParseDigest(req.arg)
	if !ok {
		RegistryError(w, http.StatusBadRequest, "DIGEST_INVALID", "provided digest did not match uploaded content")
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
		return
	}

	if !h.dockerAllowed(w, r, req.repo, req.image, auth.ActionRead) {
		return
	}

	item, err := firstFound(
		r.Context(),
		h.repos.Flatten(r.Context(), rp, req.image),
		docker.ErrBlobUnknown,
		func(ctx context.Context, member repository.Repository) (repository.Item, error) {
			return h.docker.BlobIn(ctx, member, req.image, hexDigest)
		},
	)
	if err == nil {
		var servable bool
		if servable, err = h.CanServe(r, item); err == nil && !servable {
			err = docker.ErrBlobUnknown
		}
	}

	if err != nil {
		h.dockerFail(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", req.arg)
	w.Header().Set("Content-Length", strconv.FormatInt(item.Size, 10))
	w.Header().Set("Accept-Ranges", "bytes")
	// Clients read these on HEAD for remote-cache markers.
	w.Header().Set("X-Checksum-Sha1", item.Checksums.SHA1)
	w.Header().Set("X-Checksum-Md5", item.Checksums.MD5)
	w.Header().Set("X-Checksum-Sha256", item.Checksums.SHA256)
	req.mount.fileHeaders(w.Header(), item)

	if !h.allowDownload(w, r, item) {
		return
	}

	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	rng, ok := parseRange(r.Header.Get("Range"), item.Size)
	if !ok {
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(item.Size, 10))
		RegistryError(
			w,
			http.StatusRequestedRangeNotSatisfiable,
			"RANGE_INVALID",
			"requested range not satisfiable",
		)

		return
	}

	if rng == nil {
		h.dockerStream(w, r, item)
		return
	}

	w.Header().Set("Content-Length", strconv.FormatInt(rng.End-rng.Start+1, 10))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, item.Size))
	h.dockerStreamRange(w, r, item, rng, http.StatusPartialContent)
}

func (h *Handler) dockerStream(w http.ResponseWriter, r *http.Request, item repository.Item) {
	h.dockerStreamRange(w, r, item, nil, http.StatusOK)
}

func (h *Handler) dockerStreamRange(
	w http.ResponseWriter,
	r *http.Request,
	item repository.Item,
	rng *objectstore.Range,
	status int,
) {
	rc, err := h.repos.Open(r.Context(), item, rng)
	if err != nil {
		w.Header().Del("Content-Length")
		w.Header().Del("Content-Range")
		h.dockerFail(w, r, err)

		return
	}
	defer func() {
		_ = rc.Close()
	}()

	w.WriteHeader(status)

	if _, err := copyBody(w, rc); err != nil {
		panic(http.ErrAbortHandler)
	}
}

const maxUploadChunks = docker.MaxUploadChunks

func (h *Handler) dockerUpload(w http.ResponseWriter, r *http.Request, req dockerReq) {
	target, err := h.repos.DeployTarget(r.Context(), req.repo)
	if err != nil {
		h.dockerFail(w, r, err)
		return
	}

	if !h.dockerAllowed(w, r, target, req.image, auth.ActionWrite) {
		return
	}

	user := auth.FromContext(r.Context()).Name()
	if req.arg == "" {
		if r.Method != http.MethodPost {
			RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
			return
		}

		h.dockerStartUpload(w, r, req, target, user)

		return
	}

	id, err := uuid.Parse(req.arg)
	if err != nil {
		RegistryError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return
	}

	chunks, offset, ok := parseUploadState(r.URL.Query().Get("_state"))
	if !ok {
		RegistryError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return
	}

	if err := h.docker.FindUpload(r.Context(), id.String()); err != nil {
		h.dockerFail(w, r, err)
		return
	}

	if r.Method != http.MethodPut {
		if chunks, offset, err = h.docker.UploadState(r.Context(), id.String(), chunks, offset); err != nil {
			h.dockerFail(w, r, err)
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		writeUploadStatus(w, req, id.String(), chunks, offset, http.StatusNoContent)
	case http.MethodPatch:
		// A chunk must start where the upload stands.
		if cr := r.Header.Get("Content-Range"); cr != "" {
			start, _, _ := strings.Cut(strings.TrimPrefix(cr, "bytes="), "-")
			if n, err := strconv.ParseInt(start, 10, 64); err != nil || n != offset {
				w.Header().
					Set("Location", fmt.Sprintf("%s%s/blobs/uploads/%s?_state=%d.%d", req.base, req.image, id, chunks, offset))
				w.Header().Set("Range", fmt.Sprintf("0-%d", max(offset-1, 0)))
				RegistryError(w, http.StatusRequestedRangeNotSatisfiable, "BLOB_UPLOAD_INVALID", "chunk out of order")

				return
			}
		}

		if chunks >= maxUploadChunks {
			RegistryError(w, http.StatusRequestedRangeNotSatisfiable, "BLOB_UPLOAD_INVALID", "too many chunks")
			return
		}

		limit, err := h.repos.UploadLimit(r.Context(), target)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		body := io.Reader(r.Body)

		var limited *repository.LimitedReader

		if limit > 0 {
			if offset+r.ContentLength > limit {
				h.dockerFail(w, r, repository.ErrTooLarge)
				return
			}

			limited = repository.LimitedBody(r.Body, limit-offset)
			body = limited
		}

		n, err := h.docker.AppendChunk(r.Context(), id.String(), chunks, body, r.ContentLength)
		if limited != nil && limited.Exceeded() {
			err = repository.ErrTooLarge
		}

		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		writeUploadStatus(w, req, id.String(), chunks+1, offset+n, http.StatusAccepted)
	case http.MethodPut:
		digest := r.URL.Query().Get("digest")

		hexDigest, ok := docker.ParseDigest(digest)
		if !ok {
			RegistryError(w, http.StatusBadRequest, "DIGEST_INVALID", "provided digest did not match uploaded content")
			return
		}

		size := int64(-1)
		if r.ContentLength >= 0 {
			size = offset + r.ContentLength
		}

		if _, err := h.docker.FinishUpload(
			r.Context(),
			target,
			req.image,
			id.String(),
			chunks,
			r.Body,
			size,
			hexDigest,
			user,
		); err != nil {
			h.dockerFail(w, r, err)
			return
		}

		writeBlobCreated(w, req, digest)
	case http.MethodDelete:
		h.docker.CancelUpload(r.Context(), id.String(), chunks)
		w.WriteHeader(http.StatusNoContent)
	default:
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
	}
}

func (h *Handler) dockerStartUpload(w http.ResponseWriter, r *http.Request, req dockerReq, target, user string) {
	q := r.URL.Query()
	if mount, ok := docker.ParseDigest(q.Get("mount")); ok {
		if it, err := h.docker.Blob(r.Context(), target, req.image, mount); err == nil {
			servable, err := h.CanServe(r, it)
			if err != nil {
				h.dockerFail(w, r, err)
				return
			}

			if servable {
				writeBlobCreated(w, req, q.Get("mount"))
				return
			}
		}

		mounted, err := h.dockerMount(r, req, target, mount, user)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		if mounted {
			writeBlobCreated(w, req, q.Get("mount"))
			return
		}
	}

	id := uuid.NewV4().String()

	if digest := q.Get("digest"); digest != "" {
		hexDigest, ok := docker.ParseDigest(digest)
		if !ok {
			RegistryError(w, http.StatusBadRequest, "DIGEST_INVALID", "provided digest did not match uploaded content")
			return
		}

		if _, err := h.docker.FinishUpload(
			r.Context(),
			target,
			req.image,
			id,
			0,
			r.Body,
			r.ContentLength,
			hexDigest,
			user,
		); err != nil {
			h.dockerFail(w, r, err)
			return
		}

		writeBlobCreated(w, req, digest)

		return
	}

	if err := h.docker.StartUpload(r.Context(), id); err != nil {
		h.dockerFail(w, r, err)
		return
	}

	writeUploadStatus(w, req, id, 0, 0, http.StatusAccepted)
}

// dockerMount links the layer with the hex digest into the target from the image the client names in from. It reports
// false for every reason not to, so the answer does not tell whether a source the caller cannot read exists.
func (h *Handler) dockerMount(
	r *http.Request,
	req dockerReq,
	target, hexDigest, user string,
) (bool, error) {
	sourceKey, image := req.repo, r.URL.Query().Get("from")
	if !req.repoInBase {
		sourceKey, image, _ = strings.Cut(image, "/")
	}

	if !docker.ValidImage(image) {
		return false, nil
	}

	source, err := h.repos.GetRepository(r.Context(), sourceKey)
	if errors.Is(err, repository.ErrRepositoryNotFound) || err == nil && !docker.Serves(source.Format) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if ok, err := h.CanRepo(r, source.Name, image, auth.ActionRead); err != nil || !ok {
		return false, err
	}

	for _, member := range h.repos.Flatten(r.Context(), source, image) {
		layer, err := h.docker.StoredBlob(r.Context(), member, image, hexDigest)
		if errors.Is(err, docker.ErrBlobUnknown) {
			continue
		}

		if err != nil {
			return false, err
		}

		if servable, err := h.CanServe(r, layer); err != nil {
			return false, err
		} else if !servable {
			continue
		}

		if err := h.RefuseCopy(r.Context(), layer); errors.Is(err, repository.ErrForbidden) {
			continue
		} else if err != nil {
			return false, err
		}

		return h.docker.MountBlob(r.Context(), target, req.image, hexDigest, user)
	}

	return false, nil
}

func parseUploadState(s string) (chunks int, offset int64, ok bool) {
	if s == "" {
		return 0, 0, true
	}

	c, o, found := strings.Cut(s, ".")
	chunks, err1 := strconv.Atoi(c)

	offset, err2 := strconv.ParseInt(o, 10, 64)
	if !found || err1 != nil || err2 != nil || chunks < 0 || chunks > maxUploadChunks || offset < 0 {
		return 0, 0, false
	}

	return chunks, offset, true
}

func writeUploadStatus(w http.ResponseWriter, req dockerReq, id string, chunks int, offset int64, status int) {
	w.Header().
		Set("Location", fmt.Sprintf("%s%s/blobs/uploads/%s?_state=%d.%d", req.base, req.image, id, chunks, offset))
	w.Header().Set("Docker-Upload-UUID", id)
	w.Header().Set("Range", fmt.Sprintf("0-%d", max(offset-1, 0)))
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

func writeBlobCreated(w http.ResponseWriter, req dockerReq, digest string) {
	w.Header().Set("Location", req.base+req.image+"/blobs/"+digest)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) dockerTags(w http.ResponseWriter, r *http.Request, req dockerReq, rp repository.Repository) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the operation is unsupported")
		return
	}

	if !h.dockerAllowed(w, r, req.repo, req.image, auth.ActionRead) {
		return
	}

	var tags []string

	known := false

	for _, member := range h.repos.Flatten(r.Context(), rp, req.image) {
		image := req.image
		if member.Class == "remote" {
			image = docker.UpstreamImage(h.repos.UpstreamOf(member).URL, image)
		}

		_, err := h.repos.Stat(r.Context(), member.Name, image)
		switch {
		case err == nil:
			known = true
		case errors.Is(err, repository.ErrNotFound):
			continue
		default:
			h.dockerFail(w, r, err)
			return
		}

		t, err := h.docker.Tags(r.Context(), member.Name, image)
		if err != nil {
			h.dockerFail(w, r, err)
			return
		}

		tags = append(tags, t...)
	}

	if !known {
		RegistryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
		return
	}

	slices.Sort(tags)

	tags = paginate(w, r, req.base+req.image+"/tags/list", slices.Compact(tags))
	if tags == nil {
		tags = []string{}
	}

	name := req.image
	if !req.repoInBase {
		name = req.repo + "/" + req.image
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"name": name,
		"tags": tags,
	})
}

func (h *Handler) dockerCatalog(w http.ResponseWriter, r *http.Request, base, only string) {
	names, err := h.readableImages(r, only)
	if err != nil {
		h.writeError(w, r, err)
		return
	}

	names = paginate(w, r, base+"_catalog", names)
	if names == nil {
		names = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"repositories": names,
	})
}

// RegistryV1Prefix is where Relic serves the registry v1 search API, which
// docker search uses, and its ping.
const RegistryV1Prefix = "/v1/"

func (h *Handler) dockerV1Ping(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"standalone": true,
	})
}

const (
	defaultSearchResults = 25
	maxSearchResults     = 100
)

func (h *Handler) dockerSearch(w http.ResponseWriter, r *http.Request) {
	if auth.FromContext(r.Context()).Anonymous() {
		dockerChallenge(w)
		return
	}

	q := r.URL.Query()
	query := strings.ToLower(q.Get("q"))

	perPage, err := strconv.Atoi(q.Get("n"))
	if err != nil || perPage < 1 {
		perPage = defaultSearchResults
	}

	perPage = min(perPage, maxSearchResults)

	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		page = 1
	}

	names, err := h.readableImages(r, "")
	if err != nil {
		h.writeError(w, r, err)
		return
	}

	names = slices.DeleteFunc(names, func(name string) bool {
		return !strings.Contains(strings.ToLower(name), query)
	})

	type result struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		StarCount   int    `json:"star_count"`
		IsOfficial  bool   `json:"is_official"`
		IsAutomated bool   `json:"is_automated"`
	}

	results := []result{}

	start := min(min(page-1, len(names))*perPage, len(names))
	for _, name := range names[start:min(start+perPage, len(names))] {
		results = append(results, result{
			Name: name,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":       q.Get("q"),
		"num_results": len(names),
		"num_pages":   (len(names) + perPage - 1) / perPage,
		"page":        page,
		"page_size":   perPage,
		"results":     results,
	})
}

func (h *Handler) readableImages(r *http.Request, only string) ([]string, error) {
	all, err := h.repos.ListRepositories(r.Context(), "", "")
	if err != nil {
		return nil, err
	}

	repos := slices.DeleteFunc(all, func(rp repository.Repository) bool {
		return !docker.Serves(rp.Format)
	})

	var names []string

	for _, rp := range repos {
		if only != "" && rp.Name != only {
			continue
		}

		for _, member := range h.repos.Sources(r.Context(), rp) {
			images, err := h.docker.Images(r.Context(), member.Name)
			if err != nil {
				return nil, err
			}

			for _, image := range images {
				if member.Hides(image) {
					continue
				}

				if ok, err := h.CanRepo(r, rp.Name, image, auth.ActionRead); err != nil || !ok {
					continue
				}

				if only != "" {
					names = append(names, image)
				} else {
					names = append(names, rp.Name+"/"+image)
				}
			}
		}
	}

	slices.Sort(names)

	return slices.Compact(names), nil
}

// paginate returns the page of the sorted list that the request asks for with n and last, and links to the next page at
// address.
func paginate(w http.ResponseWriter, r *http.Request, address string, list []string) []string {
	if last := r.URL.Query().Get("last"); last != "" {
		i, _ := slices.BinarySearch(list, last)
		for i < len(list) && list[i] <= last {
			i++
		}

		list = list[i:]
	}

	if n, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && n >= 0 && n < len(list) {
		list = list[:n]

		if n > 0 {
			next := url.Values{
				"n": {
					strconv.Itoa(n),
				},
				"last": {
					list[n-1],
				},
			}
			w.Header().Set("Link", "<"+address+"?"+next.Encode()+">; rel=\"next\"")
		}
	}

	return list
}

func (h *Handler) dockerFail(w http.ResponseWriter, r *http.Request, err error) {
	var unknown docker.BlobUnknownError
	switch {
	case errors.As(err, &unknown):
		RegistryError(w, http.StatusBadRequest, "MANIFEST_BLOB_UNKNOWN", unknown.Error())
	case errors.Is(err, docker.ErrManifestUnknown):
		RegistryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", err.Error())
	case errors.Is(err, docker.ErrBlobUnknown):
		RegistryError(w, http.StatusNotFound, "BLOB_UNKNOWN", err.Error())
	case errors.Is(err, docker.ErrManifestInvalid):
		RegistryError(w, http.StatusBadRequest, "MANIFEST_INVALID", err.Error())
	case errors.Is(err, docker.ErrDigestInvalid):
		RegistryError(w, http.StatusBadRequest, "DIGEST_INVALID", err.Error())
	case errors.Is(err, docker.ErrUploadUnknown):
		RegistryError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", err.Error())
	case errors.Is(err, repository.ErrNotLocal):
		RegistryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "repository does not accept pushes")
	case errors.Is(err, repository.ErrTooLarge):
		RegistryError(w, http.StatusRequestEntityTooLarge, "SIZE_INVALID", err.Error())
	case errors.Is(err, repository.ErrForbidden), errors.Is(err, repository.ErrHeld),
		errors.Is(err, repository.ErrImmutable):
		RegistryError(w, http.StatusForbidden, "DENIED", err.Error())
	case errors.Is(err, repository.ErrQuotaExceeded):
		RegistryError(w, http.StatusRequestEntityTooLarge, "DENIED", err.Error())
	default:
		h.writeError(w, r, err)
	}
}

func dockerChallenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Relic"`)
	RegistryError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
}

type dockerErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RegistryError answers a container registry error in the registry's
// error format.
func RegistryError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string][]dockerErrorBody{
		"errors": {
			{
				Code:    code,
				Message: msg,
			},
		},
	})
}

var registryErrorCodes = map[int]string{
	http.StatusUnauthorized:          "UNAUTHORIZED",
	http.StatusForbidden:             "DENIED",
	http.StatusMethodNotAllowed:      "UNSUPPORTED",
	http.StatusRequestEntityTooLarge: "SIZE_INVALID",
	http.StatusTooManyRequests:       "TOOMANYREQUESTS",
}

// RegistryStatusError answers an error the HTTP layer raises before the
// registry runs (bad credentials, rate limits) in the registry's error
// format.
func RegistryStatusError(w http.ResponseWriter, status int, message string) {
	code, ok := registryErrorCodes[status]
	if !ok {
		code = "UNKNOWN"
	}

	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	RegistryError(w, status, code, message)
}

func (h *Handler) allowImage(w http.ResponseWriter, r *http.Request, item repository.Item) bool {
	if h.blocker == nil {
		return true
	}

	d, err := h.blocker.Check(r.Context(), item.Repository, item.Path(), item.Checksums.SHA256)
	if err != nil {
		h.writeError(w, r, err)
		return false
	}

	if d.Blocked {
		RegistryError(w, http.StatusForbidden, "DENIED", "image download blocked by Relic Scan policy: "+d.Reason)
		return false
	}

	return true
}
