//go:build integration

package docker_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"relic/internal/access/auth"
	"relic/internal/artifacts/formats/docker"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

type registry struct {
	t     *testing.T
	svc   *docker.Service
	repos *repository.Service
}

func newRegistry(t *testing.T, repoKeys ...string) registry {
	t.Helper()

	log := slog.New(slog.DiscardHandler)
	blobs := objectstoretest.NewMemory()
	repos := repository.NewService(databasetest.NewDB(t), blobs, log)

	for _, key := range repoKeys {
		if err := repos.CreateRepository(
			t.Context(),
			repository.Repository{
				Name:   key,
				Class:  repository.ClassLocal,
				Format: docker.Format,
			},
		); err != nil {
			t.Fatal(err)
		}
	}

	return registry{
		t:     t,
		svc:   docker.NewService(repos, blobs, log),
		repos: repos,
	}
}

func (r registry) pushBlob(repoKey, image, content string) string {
	r.t.Helper()

	h := sha256Hex(content)
	if _, err := r.svc.FinishUpload(r.t.Context(), repoKey, image, "upload-"+h[:8], 0,
		strings.NewReader(content), int64(len(content)), h, "admin"); err != nil {
		r.t.Fatalf("push %q: %v", content, err)
	}

	return h
}

func (r registry) pushImage(repoKey, image, ref, layer string) string {
	r.t.Helper()

	manifest := r.imageManifest(repoKey, image, layer)
	r.putManifest(repoKey, image, ref, docker.MediaTypeOCIManifest, manifest)

	return manifest
}

func (r registry) imageManifest(repoKey, image, layer string) string {
	r.t.Helper()

	config := `{"architecture":"amd64","os":"linux"}`
	configDigest := r.pushBlob(repoKey, image, config)
	layerDigest := r.pushBlob(repoKey, image, layer)
	manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"sha256:%s","size":%d},`+
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":"sha256:%s","size":%d}]}`,
		configDigest, len(config), layerDigest, len(layer))

	return manifest
}

func (r registry) putManifest(repoKey, image, ref, mediaType, manifest string) {
	r.t.Helper()

	if _, err := r.svc.PutManifest(r.t.Context(), docker.PushInput{
		Repository:  repoKey,
		Image:       image,
		Reference:   ref,
		ContentType: mediaType,
		Manifest:    []byte(manifest),
		User:        "admin",
	}); err != nil {
		r.t.Fatalf("push %s:%s: %v", image, ref, err)
	}
}

func (r registry) manifestErr(repoKey, image, ref string) error {
	r.t.Helper()

	_, err := r.svc.GetManifest(r.t.Context(), repoKey, image, ref)

	return err
}

func (r registry) tags(repoKey, image string) []string {
	r.t.Helper()

	tags, err := r.svc.Tags(r.t.Context(), repoKey, image)
	if err != nil {
		r.t.Fatal(err)
	}

	return tags
}

func TestDeletingATagKeepsTheImageNamedAfterIt(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local")
	reg.pushImage("docker-local", "app/b", "latest", "the nested image's layer")
	reg.pushImage("docker-local", "app", "b", "the tag's layer")

	if err := reg.svc.DeleteManifest(t.Context(), "docker-local", "app", "b", "alice"); err != nil {
		t.Fatal(err)
	}

	if err := reg.manifestErr("docker-local", "app", "b"); !errors.Is(err, docker.ErrManifestUnknown) {
		t.Errorf("app:b after its delete = %v, want ErrManifestUnknown", err)
	}

	if err := reg.manifestErr("docker-local", "app/b", "latest"); err != nil {
		t.Errorf("app/b:latest after deleting tag b of app: %v", err)
	}

	if got := reg.tags("docker-local", "app/b"); !slices.Equal(got, []string{
		"latest",
	}) {
		t.Errorf("tags of app/b = %v, want [latest]", got)
	}
}

func TestADeletedTagCanBeRestored(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	reg := newRegistry(t, "docker-local")
	reg.pushImage("docker-local", "app", "1", "the layer")

	if err := reg.svc.DeleteManifest(ctx, "docker-local", "app", "1", "alice"); err != nil {
		t.Fatal(err)
	}

	if err := reg.repos.RestoreFromTrash(ctx, "docker-local/app/1", "", "", "admin"); err != nil {
		t.Fatal(err)
	}

	if err := reg.manifestErr("docker-local", "app", "1"); err != nil {
		t.Errorf("app:1 after its restore: %v", err)
	}

	if _, err := reg.svc.Blob(ctx, "docker-local", "app", sha256Hex("the layer")); err != nil {
		t.Errorf("layer of app:1 after its restore: %v", err)
	}
}

func TestSimultaneousPushesToATagLeaveACompleteImage(t *testing.T) {
	t.Parallel()

	const tags, pushes = 20, 4

	ctx := t.Context()
	reg := newRegistry(t, "docker-local")

	for tag := range tags {
		ref := fmt.Sprintf("t%d", tag)
		manifests := make([]string, pushes)

		for i := range manifests {
			manifests[i] = reg.imageManifest("docker-local", "app", fmt.Sprintf("layer %d of %s", i, ref))
		}

		var wg sync.WaitGroup

		start := make(chan struct{})

		for _, manifest := range manifests {
			wg.Go(func() {
				<-start

				if _, err := reg.svc.PutManifest(ctx, docker.PushInput{
					Repository:  "docker-local",
					Image:       "app",
					Reference:   ref,
					ContentType: docker.MediaTypeOCIManifest,
					Manifest:    []byte(manifest),
					User:        "admin",
				}); err != nil {
					t.Errorf("push %s: %v", ref, err)
				}
			})
		}

		close(start)
		wg.Wait()

		stored, err := reg.svc.GetManifest(ctx, "docker-local", "app", ref)
		if err != nil {
			t.Fatal(err)
		}

		pushed := slices.IndexFunc(manifests, func(manifest string) bool {
			return stored.Digest == "sha256:"+sha256Hex(manifest)
		})
		if pushed < 0 {
			t.Fatalf("%s holds %s, which nobody pushed", ref, stored.Digest)
		}

		layer := sha256Hex(fmt.Sprintf("layer %d of %s", pushed, ref))
		if _, err := reg.repos.Stat(ctx, "docker-local", "app/"+ref+"/"+docker.LayerName(layer)); err != nil {
			t.Errorf("layer of the image %s holds: %v", ref, err)
		}
	}
}

func (r registry) assertCompleteByDigest(repoKey, image, manifest, layer string) {
	r.t.Helper()

	digest := "sha256:" + sha256Hex(manifest)

	stored, err := r.svc.GetManifest(r.t.Context(), repoKey, image, digest)
	if err != nil {
		r.t.Errorf("%s@%s: %v", image, digest, err)
		return
	}

	if stored.Digest != digest {
		r.t.Errorf("%s@%s answers with %s", image, digest, stored.Digest)
	}

	layerFile := stored.Item.Parent + "/" + docker.LayerName(sha256Hex(layer))
	if _, err := r.repos.Stat(r.t.Context(), repoKey, layerFile); err != nil {
		r.t.Errorf("%s: %v", layerFile, err)
	}
}

func (r registry) imageIndex(manifest string) string {
	return fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json",`+
		`"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":%d,`+
		`"platform":{"os":"linux","architecture":"amd64"}}]}`, sha256Hex(manifest), len(manifest))
}

func TestAReplacedImageIsGone(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		replace func(reg registry)
	}{
		{
			name: "by a push",
			replace: func(reg registry) {
				reg.pushImage("docker-prod", "app", "1", "the new layer")
			},
		},
		{
			name: "by a push of a multi-platform image",
			replace: func(reg registry) {
				reg.putManifest(
					"docker-prod",
					"app",
					"1",
					docker.MediaTypeOCIIndex,
					reg.imageIndex(reg.pushImage("docker-prod", "app", "amd64", "the new layer")),
				)
			},
		},
		{
			name: "by a promotion",
			replace: func(reg registry) {
				reg.pushImage("docker-local", "app", "1", "the new layer")

				if err := reg.svc.Promote(reg.t.Context(), docker.PromoteInput{
					SourceRepository: "docker-local",
					TargetRepository: "docker-prod",
					Image:            "app",
					Tag:              "1",
					User:             "admin",
				}); err != nil {
					reg.t.Fatal(err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg := newRegistry(t, "docker-local", "docker-prod")
			replaced := reg.pushImage("docker-prod", "app", "1", "the old layer")

			tt.replace(reg)

			if err := reg.manifestErr(
				"docker-prod",
				"app",
				"sha256:"+sha256Hex(replaced),
			); !errors.Is(err, docker.ErrManifestUnknown) {
				t.Errorf("replaced image = %v, want ErrManifestUnknown", err)
			}

			if _, err := reg.svc.Blob(
				t.Context(),
				"docker-prod",
				"app",
				sha256Hex("the old layer"),
			); !errors.Is(err, docker.ErrBlobUnknown) {
				t.Errorf("layer of the replaced image = %v, want ErrBlobUnknown", err)
			}

			if err := reg.manifestErr("docker-prod", "app", "1"); err != nil {
				t.Errorf("app:1 after its image was replaced: %v", err)
			}
		})
	}
}

func TestReplacingATagIsRefused(t *testing.T) {
	t.Parallel()

	onlyWrite := func(_, _ string, action auth.Action) bool {
		return action != auth.ActionDelete
	}

	tests := []struct {
		name      string
		immutable bool
		permits   func(repoKey, path string, action auth.Action) bool
		want      error
	}{
		{
			name:    "without delete permission",
			permits: onlyWrite,
			want:    repository.ErrForbidden,
		},
		{
			name:      "in an immutable repository",
			immutable: true,
			want:      repository.ErrImmutable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			reg := newRegistry(t, "docker-local", "docker-prod")
			released := reg.pushImage("docker-prod", "app", "1", "the released layer")
			other := reg.imageManifest("docker-prod", "app", "the other layer")
			index := reg.imageIndex(released)

			reg.putManifest("docker-local", "app", "1", docker.MediaTypeOCIIndex, reg.imageIndex(
				reg.pushImage("docker-local", "app", "amd64", "the amd64 layer")))

			prod, err := reg.repos.GetRepository(ctx, "docker-prod")
			if err != nil {
				t.Fatal(err)
			}

			prod.Config.Immutable = tt.immutable
			if err := reg.repos.UpdateRepository(ctx, prod); err != nil {
				t.Fatal(err)
			}

			push := func(tag, mediaType, manifest string) error {
				_, err := reg.svc.PutManifest(ctx, docker.PushInput{
					Repository:  "docker-prod",
					Image:       "app",
					Reference:   tag,
					ContentType: mediaType,
					Manifest:    []byte(manifest),
					User:        "publisher",
					Permits:     tt.permits,
				})

				return err
			}

			if err := push("1", docker.MediaTypeOCIManifest, other); !errors.Is(err, tt.want) {
				t.Errorf("push of another image = %v, want %v", err, tt.want)
			}

			if err := push("1", docker.MediaTypeOCIIndex, index); !errors.Is(err, tt.want) {
				t.Errorf("push of a multi-platform image = %v, want %v", err, tt.want)
			}

			if err := reg.svc.Promote(ctx, docker.PromoteInput{
				SourceRepository: "docker-local",
				TargetRepository: "docker-prod",
				Image:            "app",
				Tag:              "1",
				Copy:             true,
				User:             "publisher",
				Permits:          tt.permits,
			}); !errors.Is(err, tt.want) {
				t.Errorf("promotion of a multi-platform image = %v, want %v", err, tt.want)
			}

			stored, err := reg.svc.GetManifest(ctx, "docker-prod", "app", "1")
			if err != nil {
				t.Fatal(err)
			}

			if stored.Digest != "sha256:"+sha256Hex(released) {
				t.Errorf("app:1 is %s after the refusals, want the released image", stored.Digest)
			}

			reg.assertCompleteByDigest("docker-prod", "app", released, "the released layer")

			if err := push("1", docker.MediaTypeOCIManifest, released); err != nil {
				t.Errorf("push of the same image: %v", err)
			}

			if err := push("2", docker.MediaTypeOCIManifest, released); err != nil {
				t.Errorf("push to a new tag: %v", err)
			}
		})
	}
}

func TestAnIndexKeepsTheImageOfTheTagItReplaces(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local")
	platformManifest := reg.pushImage("docker-local", "app", "1", "the layer")
	reg.putManifest("docker-local", "app", "1", docker.MediaTypeOCIIndex, reg.imageIndex(platformManifest))

	reg.assertCompleteByDigest("docker-local", "app", platformManifest, "the layer")
}

func TestPromotingAnImageOverAMultiPlatformTagReplacesIt(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local", "docker-prod")
	platformManifest := reg.pushImage("docker-prod", "app", "amd64", "the old layer")
	reg.putManifest("docker-prod", "app", "1", docker.MediaTypeOCIIndex, reg.imageIndex(platformManifest))
	promoted := reg.pushImage("docker-local", "app", "1", "the new layer")

	if err := reg.svc.Promote(t.Context(), docker.PromoteInput{
		SourceRepository: "docker-local",
		TargetRepository: "docker-prod",
		Image:            "app",
		Tag:              "1",
		User:             "admin",
	}); err != nil {
		t.Fatal(err)
	}

	stored, err := reg.svc.GetManifest(t.Context(), "docker-prod", "app", "1")
	if err != nil {
		t.Fatal(err)
	}

	if stored.Digest != "sha256:"+sha256Hex(promoted) {
		t.Errorf("app:1 is %s, want the promoted image", stored.Digest)
	}
}

func TestRemovingATagKeepsThePlatformImageAnotherTagNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		remove func(reg registry) error
	}{
		{
			name: "deleted",
			remove: func(reg registry) error {
				return reg.svc.DeleteManifest(reg.t.Context(), "docker-local", "app", "amd64", "alice")
			},
		},
		{
			name: "replaced by a push",
			remove: func(reg registry) error {
				reg.pushImage("docker-local", "app", "amd64", "the new layer")
				return nil
			},
		},
		{
			name: "moved by a promotion",
			remove: func(reg registry) error {
				return reg.svc.Promote(reg.t.Context(), docker.PromoteInput{
					SourceRepository: "docker-local",
					TargetRepository: "docker-prod",
					Image:            "app",
					Tag:              "amd64",
					User:             "admin",
				})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reg := newRegistry(t, "docker-local", "docker-prod")
			platformManifest := reg.pushImage("docker-local", "app", "amd64", "the layer")
			reg.putManifest("docker-local", "app", "1", docker.MediaTypeOCIIndex, reg.imageIndex(platformManifest))

			if err := tt.remove(reg); err != nil {
				t.Fatal(err)
			}

			stored, err := reg.svc.GetManifest(t.Context(), "docker-local", "app", "amd64")
			if err != nil && !errors.Is(err, docker.ErrManifestUnknown) {
				t.Fatal(err)
			}

			if stored.Digest == "sha256:"+sha256Hex(platformManifest) {
				t.Error("app:amd64 still holds the removed image")
			}

			reg.assertCompleteByDigest("docker-local", "app", platformManifest, "the layer")
		})
	}
}

func TestAPushSucceedsWithoutSpaceToKeepThePlatformImage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	reg := newRegistry(t, "docker-local")
	replaced := reg.pushImage("docker-local", "app", "1", strings.Repeat("old", 10_000))
	reg.putManifest("docker-local", "app", "multi", docker.MediaTypeOCIIndex, reg.imageIndex(replaced))

	limited, err := reg.repos.GetRepository(ctx, "docker-local")
	if err != nil {
		t.Fatal(err)
	}

	limited.Config.MaxStorage = 35_000
	if err := reg.repos.UpdateRepository(ctx, limited); err != nil {
		t.Fatal(err)
	}

	pushed := reg.pushImage("docker-local", "app", "1", "the new layer")
	reg.assertCompleteByDigest("docker-local", "app", pushed, "the new layer")

	if err := reg.manifestErr(
		"docker-local",
		"app",
		"sha256:"+sha256Hex(replaced),
	); !errors.Is(err, docker.ErrManifestUnknown) {
		t.Errorf("replaced image = %v, want ErrManifestUnknown", err)
	}
}

func TestPromotingATagLeavesTheImageNamedAfterIt(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local", "docker-prod")
	reg.pushImage("docker-local", "app/b", "latest", "the nested image's layer")
	reg.pushImage("docker-local", "app", "b", "the tag's layer")

	if err := reg.svc.Promote(t.Context(), docker.PromoteInput{
		SourceRepository: "docker-local",
		TargetRepository: "docker-prod",
		Image:            "app",
		Tag:              "b",
		User:             "admin",
	}); err != nil {
		t.Fatal(err)
	}

	if err := reg.manifestErr("docker-prod", "app", "b"); err != nil {
		t.Errorf("promoted app:b: %v", err)
	}

	if err := reg.manifestErr("docker-local", "app/b", "latest"); err != nil {
		t.Errorf("app/b:latest after promoting tag b of app: %v", err)
	}

	if err := reg.manifestErr("docker-prod", "app/b", "latest"); !errors.Is(err, docker.ErrManifestUnknown) {
		t.Errorf("app/b:latest in the target = %v, want ErrManifestUnknown", err)
	}
}

func TestManifestDigestsBelongToOneImage(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local")
	manifest := reg.pushImage("docker-local", "app/b", "latest", "a shared layer")
	reg.pushImage("docker-local", "app/c", "only", "a shared layer")

	digest := "sha256:" + sha256Hex(manifest)

	if err := reg.manifestErr("docker-local", "app", digest); !errors.Is(err, docker.ErrManifestUnknown) {
		t.Errorf("app@digest held only by app/b and app/c = %v, want ErrManifestUnknown", err)
	}

	if err := reg.svc.DeleteManifest(t.Context(), "docker-local", "app", digest, "alice"); !errors.Is(
		err,
		docker.ErrManifestUnknown,
	) {
		t.Errorf("deleting app@digest = %v, want ErrManifestUnknown", err)
	}

	for _, image := range []string{
		"app/b",
		"app/c",
	} {
		if err := reg.manifestErr("docker-local", image, digest); err != nil {
			t.Errorf("%s@digest: %v", image, err)
		}
	}

	if err := reg.svc.DeleteManifest(t.Context(), "docker-local", "app/b", digest, "alice"); err != nil {
		t.Fatal(err)
	}

	if got := reg.tags("docker-local", "app/c"); !slices.Equal(got, []string{
		"only",
	}) {
		t.Errorf("tags of app/c after deleting app/b@digest = %v, want [only]", got)
	}
}

func TestMovingOneTagOfAnIndexKeepsTheOtherTagsPullable(t *testing.T) {
	t.Parallel()

	reg := newRegistry(t, "docker-local", "docker-prod")
	amd64 := reg.imageManifest("docker-local", "multi", "the amd64 layer")
	arm64 := reg.imageManifest("docker-local", "multi", "the arm64 layer")

	children := []string{
		"sha256:" + sha256Hex(amd64),
		"sha256:" + sha256Hex(arm64),
	}
	reg.putManifest("docker-local", "multi", children[0], docker.MediaTypeOCIManifest, amd64)
	reg.putManifest("docker-local", "multi", children[1], docker.MediaTypeOCIManifest, arm64)

	index := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[`+
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":%q,"size":%d,`+
		`"platform":{"os":"linux","architecture":"amd64"}},`+
		`{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":%q,"size":%d,`+
		`"platform":{"os":"linux","architecture":"arm64"}}]}`,
		children[0], len(amd64), children[1], len(arm64))
	for _, tag := range []string{
		"1",
		"latest",
	} {
		reg.putManifest("docker-local", "multi", tag, docker.MediaTypeOCIIndex, index)
	}

	promote := func(tag string) {
		t.Helper()

		if err := reg.svc.Promote(t.Context(), docker.PromoteInput{
			SourceRepository: "docker-local",
			TargetRepository: "docker-prod",
			Image:            "multi",
			Tag:              tag,
			User:             "admin",
		}); err != nil {
			t.Fatal(err)
		}
	}

	promote("1")

	for _, child := range children {
		if err := reg.manifestErr("docker-local", "multi", child); err != nil {
			t.Errorf("platform manifest %s of latest after moving tag 1: %v", child, err)
		}

		if err := reg.manifestErr("docker-prod", "multi", child); err != nil {
			t.Errorf("platform manifest %s of the moved tag 1: %v", child, err)
		}
	}

	promote("latest")

	for _, child := range children {
		if err := reg.manifestErr("docker-local", "multi", child); !errors.Is(err, docker.ErrManifestUnknown) {
			t.Errorf("platform manifest %s after moving every tag of it = %v, want ErrManifestUnknown", child, err)
		}

		if err := reg.manifestErr("docker-prod", "multi", child); err != nil {
			t.Errorf("platform manifest %s in the target: %v", child, err)
		}
	}
}
