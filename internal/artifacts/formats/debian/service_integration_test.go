//go:build integration

package debian

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"

	"relic/internal/access/auth"
	"relic/internal/artifacts/repository"
	"relic/internal/artifacts/signingkey"
	"relic/internal/platform/database/databasetest"
	"relic/internal/platform/objectstore/objectstoretest"
)

func TestMain(m *testing.M) { databasetest.Main(m) }

type debianFixture struct {
	repos   *repository.Service
	keys    *signingkey.Service
	svc     *Service
	local   repository.Repository
	virtual repository.Repository
	clock   atomic.Int64
	restart func() *Service
}

func newDebianFixture(t testing.TB) *debianFixture {
	t.Helper()

	ctx := t.Context()
	log := slog.New(slog.DiscardHandler)
	db := databasetest.NewDB(t)
	blobs := objectstoretest.NewMemory()
	repos := repository.NewService(db, blobs, log)

	for _, r := range []repository.Repository{
		{
			Name:   "deb-local",
			Class:  repository.ClassLocal,
			Format: repository.FormatDebian,
		},
		{
			Name:   "deb",
			Class:  repository.ClassVirtual,
			Format: repository.FormatDebian,
			Config: repository.Config{
				Virtual: &repository.VirtualConfig{
					Members: []string{
						"deb-local",
					},
				},
			},
		},
	} {
		if err := repos.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	f := &debianFixture{
		repos: repos,
		keys:  signingkey.New(db, nil),
	}
	f.svc = NewService(db, repos, f.keys, blobs, log)

	f.restart = func() *Service {
		return NewService(db, repos, f.keys, blobs, log)
	}

	var err error
	if f.local, err = repos.GetRepository(ctx, "deb-local"); err != nil {
		t.Fatal(err)
	}

	if f.virtual, err = repos.GetRepository(ctx, "deb"); err != nil {
		t.Fatal(err)
	}

	f.clock.Store(time.Now().Unix())
	f.svc.now = func() time.Time {
		return time.Unix(f.clock.Load(), 0)
	}
	f.svc.wait = func(ctx context.Context, d time.Duration) error {
		f.clock.Add(int64(math.Ceil(d.Seconds())))

		return ctx.Err()
	}

	return f
}

func (f *debianFixture) advance(d time.Duration) { f.clock.Add(int64(d / time.Second)) }

func (f *debianFixture) deploy(t testing.TB, name string, props repository.Properties) string {
	t.Helper()

	body := "deb " + name
	props[PropControl] = []string{
		"Package: " + name + "\nVersion: 1.0\nArchitecture: amd64\nDescription: " + strings.Repeat("x", 2000) + "\n",
	}
	itemPath := "pool/" + name + "_1.0_amd64.deb"

	if _, err := f.repos.Deploy(t.Context(), repository.DeployInput{
		Repository: f.local.Name,
		Path:       itemPath,
		Body:       strings.NewReader(body),
		Size:       int64(len(body)),
		User:       "test",
		Props:      props,
	}); err != nil {
		t.Fatal(err)
	}

	return itemPath
}

func (f *debianFixture) packages(t *testing.T, r repository.Repository, dist, file string) []string {
	t.Helper()

	return f.packagesFor(t, t.Context(), r, dist, file)
}

func (f *debianFixture) packagesFor(
	t *testing.T,
	ctx context.Context,
	r repository.Repository,
	dist, file string,
) []string {
	t.Helper()

	d, err := f.svc.Distribution(ctx, r, dist)
	if err != nil {
		t.Fatalf("%s %s: %v", r.Name, dist, err)
	}

	paragraphs := Paragraphs(d.Files[file])
	names := make([]string, 0, len(paragraphs))

	for _, p := range paragraphs {
		names = append(names, Field(p, "Package"))
	}

	return names
}

func (f *debianFixture) releaseDate(t *testing.T, dist string) time.Time {
	t.Helper()

	d, err := f.svc.Distribution(t.Context(), f.local, dist)
	if err != nil {
		t.Fatal(err)
	}

	date, err := time.Parse(time.RFC1123Z, Field(string(d.Release), "Date"))
	if err != nil {
		t.Fatalf("Release Date: %v\n%s", err, d.Release)
	}

	return date
}

func TestDistributionMemberErrors(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)

	if _, err := f.svc.Distribution(t.Context(), f.local, "bookworm"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("a distribution no member has = %v, want ErrNotFound", err)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := f.svc.collectLists(cancelled, f.local, "bookworm")
	if err == nil || errors.Is(err, repository.ErrNotFound) {
		t.Errorf("a distribution every member failed to read = %v, want the members' error", err)
	}
}

func TestDistributionServesTheBuiltCopyWhileItRebuilds(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}
	f.deploy(t, "first", bookworm)

	const file = "main/binary-amd64/Packages"

	if got := f.packages(t, f.virtual, "bookworm", file); !slices.Equal(got, []string{
		"first",
	}) {
		t.Fatalf("the first build lists %v", got)
	}

	f.deploy(t, "second", bookworm)
	f.advance(31 * time.Second)

	if got := f.packages(t, f.virtual, "bookworm", file); !slices.Equal(got, []string{
		"first",
	}) {
		t.Errorf("an expired index = %v, want the built copy served while it rebuilds", got)
	}

	f.svc.indexes.Wait()

	if got := f.packages(t, f.virtual, "bookworm", file); !slices.Equal(got, []string{
		"first",
		"second",
	}) {
		t.Errorf("after the rebuild = %v, want both packages", got)
	}
}

type hidingVisibility struct {
	repo, hidden string
}

func (v hidingVisibility) Visible(repoKey, path string) bool {
	return repoKey != v.repo || !strings.HasPrefix(path, v.hidden)
}

func (v hidingVisibility) Restricted(repoKey string) bool { return repoKey == v.repo }

func TestDistributionServesCallersNoMemberRestrictsFromTheCache(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}
	f.deploy(t, "first", bookworm)

	const file = "main/binary-amd64/Packages"

	ctx := repository.WithVisibility(t.Context(), hidingVisibility{
		repo: "another-repository",
	})

	if got := f.packagesFor(t, ctx, f.virtual, "bookworm", file); !slices.Equal(got, []string{
		"first",
	}) {
		t.Fatalf("the first build lists %v", got)
	}

	f.deploy(t, "second", bookworm)

	if got := f.packagesFor(t, ctx, f.virtual, "bookworm", file); !slices.Equal(got, []string{
		"first",
	}) {
		t.Errorf("a second request = %v, want the cached build", got)
	}
}

func TestDistributionHidesARestrictedMembersPackages(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}
	f.deploy(t, "shown", bookworm)
	f.deploy(t, "hidden", bookworm)

	const file = "main/binary-amd64/Packages"

	if got := f.packages(t, f.virtual, "bookworm", file); len(got) != 2 {
		t.Fatalf("an unfiltered build lists %v, want both packages", got)
	}

	ctx := repository.WithVisibility(t.Context(), hidingVisibility{
		repo:   f.local.Name,
		hidden: "pool/hidden",
	})

	for range 2 {
		if got := f.packagesFor(t, ctx, f.virtual, "bookworm", file); !slices.Equal(got, []string{
			"shown",
		}) {
			t.Errorf("a caller who may not see pool/hidden gets %v, want shown only", got)
		}
	}
}

func releasedHashes(t *testing.T, release []byte, file string) []string {
	t.Helper()

	var hashes []string

	for line := range strings.Lines(string(release)) {
		fields := strings.Fields(line)
		if len(fields) == 3 && len(fields[0]) == 64 && strings.TrimSuffix(fields[2], ".gz") == file {
			hashes = append(hashes, fields[0])
		}
	}

	if len(hashes) != 2 {
		t.Fatalf("Release lists %d SHA-256 sums of %s, want 2:\n%s", len(hashes), file, release)
	}

	return hashes
}

func TestListByHashServesTheListsOfEarlierReleases(t *testing.T) {
	t.Parallel()

	const folder = "main/binary-amd64"

	as := func(ctx context.Context, user, hidden string) context.Context {
		return repository.WithVisibility(auth.WithPrincipal(ctx, auth.Principal{
			Username: user,
		}), hidingVisibility{
			repo:   "deb-local",
			hidden: hidden,
		})
	}

	for _, tt := range []struct {
		name    string
		virtual bool
		reader  func(context.Context) context.Context
		later   func(context.Context) context.Context
		want    error
	}{
		{
			name: "a local repository",
		},
		{
			name:    "a virtual repository",
			virtual: true,
		},
		{
			name: "a caller who sees part of the repository",
			reader: func(ctx context.Context) context.Context {
				return as(ctx, "dev", "pool/hidden")
			},
			later: func(ctx context.Context) context.Context {
				return as(ctx, "dev", "pool/hidden")
			},
		},
		{
			name: "a list of another caller",
			later: func(ctx context.Context) context.Context {
				return as(ctx, "dev", "pool/hidden")
			},
			want: repository.ErrNotFound,
		},
		{
			name: "a caller who lost sight of a listed package",
			reader: func(ctx context.Context) context.Context {
				return as(ctx, "dev", "pool/hidden")
			},
			later: func(ctx context.Context) context.Context {
				return as(ctx, "dev", "pool/first")
			},
			want: repository.ErrNotFound,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newDebianFixture(t)
			bookworm := repository.Properties{
				PropDistribution: {
					"bookworm",
				},
			}
			f.deploy(t, "first", bookworm)
			f.deploy(t, "hidden", bookworm)

			r := f.local
			if tt.virtual {
				r = f.virtual
			}

			reader, later := t.Context(), t.Context()
			if tt.reader != nil {
				reader = tt.reader(reader)
			}

			if tt.later != nil {
				later = tt.later(later)
			}

			release, err := f.svc.Release(reader, r, "bookworm")
			if err != nil {
				t.Fatal(err)
			}

			f.deploy(t, "second", bookworm)
			f.advance(time.Hour)

			restarted := f.restart()

			for _, hash := range releasedHashes(t, release, folder+"/Packages") {
				list, err := restarted.ListByHash(later, r, "bookworm", folder+"/by-hash/SHA256/"+hash)
				if !errors.Is(err, tt.want) {
					t.Errorf("the list %s of the earlier Release = %v, want %v", hash, err, tt.want)
				}

				if err == nil && sha256Of(list) != hash {
					t.Errorf("the list served for %s has the SHA-256 %s", hash, sha256Of(list))
				}
			}

			current, err := restarted.Release(later, r, "bookworm")
			if err != nil {
				t.Fatal(err)
			}

			for _, hash := range releasedHashes(t, current, folder+"/Packages") {
				if _, err := restarted.ListByHash(later, r, "bookworm", folder+"/by-hash/SHA256/"+hash); err != nil {
					t.Errorf("the list %s of the current Release = %v", hash, err)
				}
			}

			for _, address := range []string{
				folder + "/by-hash/SHA256/" + strings.Repeat("a", 64),
				folder + "/by-hash/SHA256/../../Packages",
				folder + "/by-hash/MD5Sum/" + strings.Repeat("a", 32),
			} {
				if _, err := restarted.ListByHash(
					later,
					r,
					"bookworm",
					address,
				); !errors.Is(
					err,
					repository.ErrNotFound,
				) {
					t.Errorf("%s = %v, want not found", address, err)
				}
			}
		})
	}
}

func TestDistributionListsEveryComponentAndArchitecture(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	f.deploy(t, "hello", repository.Properties{
		PropDistribution: {
			"bookworm",
			"trixie",
		},
		PropComponent: {
			"main",
			"contrib",
		},
		PropArchitecture: {
			"amd64",
			"arm64",
		},
	})

	for _, dist := range []string{
		"bookworm",
		"trixie",
	} {
		d, err := f.svc.Distribution(t.Context(), f.local, dist)
		if err != nil {
			t.Fatal(err)
		}

		if !slices.Equal(d.Components, []string{
			"contrib",
			"main",
		}) || !slices.Equal(d.Architectures, []string{
			"amd64",
			"arm64",
		}) {
			t.Errorf("%s has components %v and architectures %v, want contrib main and amd64 arm64",
				dist, d.Components, d.Architectures)
		}

		for _, file := range []string{
			"main/binary-amd64/Packages",
			"main/binary-arm64/Packages",
			"contrib/binary-amd64/Packages",
			"contrib/binary-arm64/Packages",
		} {
			if got := f.packages(t, f.local, dist, file); !slices.Equal(got, []string{
				"hello",
			}) {
				t.Errorf("%s %s lists %v, want hello", dist, file, got)
			}
		}
	}
}

func TestDistributionReleaseDateMovesForward(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}
	f.deploy(t, "older", bookworm)
	newest := f.deploy(t, "newest", bookworm)

	before := f.releaseDate(t, "bookworm")

	f.advance(time.Minute)

	if again := f.releaseDate(t, "bookworm"); !again.Equal(before) {
		t.Errorf("the Date of unchanged indexes moved from %s to %s", before, again)
	}

	if err := f.repos.Delete(t.Context(), f.local.Name, newest); err != nil {
		t.Fatal(err)
	}

	f.clock.Store(before.Unix())

	if after := f.releaseDate(t, "bookworm"); !after.After(before) {
		t.Errorf("after deleting the newest package the Date is %s, want later than %s", after, before)
	}

	previous := f.releaseDate(t, "bookworm")

	for i := range 25 {
		f.deploy(t, fmt.Sprintf("quick%02d", i), bookworm)

		date := f.releaseDate(t, "bookworm")
		if !date.After(previous) {
			t.Errorf("after change %d the Date is %s, want later than %s", i, date, previous)
		}

		if lead := date.Sub(f.svc.now()); lead > 5*time.Second {
			t.Errorf("after change %d the Date is %s ahead of the clock, want 5s at most", i, lead)
		}

		previous = date
	}

	restricted := repository.WithVisibility(t.Context(), hidingVisibility{
		repo:   f.local.Name,
		hidden: "pool/older",
	})
	clock := f.clock.Load()

	for i := range 10 {
		f.deploy(t, fmt.Sprintf("restricted%d", i), bookworm)

		if _, err := f.svc.Distribution(restricted, f.local, "bookworm"); err != nil {
			t.Fatal(err)
		}
	}

	if f.clock.Load() != clock {
		t.Error("a restricted caller waited for a Date")
	}

	if date := f.releaseDate(t, "bookworm"); !date.Equal(previous.Add(time.Second)) {
		t.Errorf("after requests of a restricted caller the Date is %s, want one second after %s", date, previous)
	}

	f.advance(-time.Hour)
	f.deploy(t, "after-the-clock-was-set-back", bookworm)

	if lead := f.releaseDate(t, "bookworm").Sub(f.svc.now()); lead > 5*time.Second {
		t.Errorf("after the clock was set back the Date is %s ahead of it, want 5s at most", lead)
	}
}

func TestConcurrentRequestsShareAReleaseDate(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	f.svc.now, f.svc.wait = time.Now, waitFor
	replicas := []*Service{
		f.svc,
		f.restart(),
	}
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}

	for i := range 8 {
		f.deploy(t, fmt.Sprintf("quick%d", i), bookworm)
		f.releaseDate(t, "bookworm")
	}

	f.deploy(t, "last", bookworm)

	const requests = 20

	var wg sync.WaitGroup

	releases := make([]string, requests)
	started := time.Now()

	for i := range requests {
		wg.Go(func() {
			d, err := replicas[i%len(replicas)].Distribution(t.Context(), f.local, "bookworm")
			if err != nil {
				t.Error(err)
				return
			}

			releases[i] = string(d.Release)
		})
	}

	wg.Wait()

	if elapsed := time.Since(started); elapsed > requests*time.Second/2 {
		t.Errorf("%d concurrent requests took %s: they waited one after the other", requests, elapsed)
	}

	slices.Sort(releases)

	if distinct := slices.Compact(releases); len(distinct) != 1 {
		t.Errorf("%d concurrent requests got %d different Release files, want 1", requests, len(distinct))
	}

	date, err := time.Parse(time.RFC1123Z, Field(releases[0], "Date"))
	if err != nil {
		t.Fatal(err)
	}

	if lead := time.Until(date); lead > 5*time.Second {
		t.Errorf("the Date is %s ahead of the clock, want 5s at most", lead)
	}
}

func TestReleaseDatesWhilePackagesAreUploaded(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	f.svc.now, f.svc.wait = time.Now, waitFor
	replicas := []*Service{
		f.svc,
		f.restart(),
	}
	bookworm := repository.Properties{
		PropDistribution: {
			"bookworm",
		},
	}
	f.deploy(t, "first", bookworm)

	uploaded := make(chan struct{})

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		releases = map[time.Time]string{}
	)

	for client := range 4 {
		wg.Go(func() {
			var previous time.Time

			for {
				select {
				case <-uploaded:
					return
				default:
				}

				d, err := replicas[client%len(replicas)].Distribution(t.Context(), f.local, "bookworm")
				if err != nil {
					t.Error(err)
					return
				}

				date, err := time.Parse(time.RFC1123Z, Field(string(d.Release), "Date"))
				if err != nil {
					t.Error(err)
					return
				}

				if lead := time.Until(date); lead > 5*time.Second {
					t.Errorf("the Date is %s ahead of the clock, want 5s at most", lead)
				}

				if date.Before(previous) {
					t.Errorf("the Date went back from %s to %s", previous, date)
				}

				previous = date

				mu.Lock()

				if other, found := releases[date]; found && other != string(d.Release) {
					t.Errorf("two different Release files have the Date %s", date)
				}

				releases[date] = string(d.Release)

				mu.Unlock()
			}
		})
	}

	for i := range 25 {
		f.deploy(t, fmt.Sprintf("quick%02d", i), bookworm)
		time.Sleep(40 * time.Millisecond)
	}

	close(uploaded)
	wg.Wait()
}

func TestSignWithEveryKeyPair(t *testing.T) {
	t.Parallel()

	f := newDebianFixture(t)
	rotating := f.local
	rotating.Config.SigningKey, rotating.Config.SecondarySigningKey = "deb-old", "deb-new"
	release := []byte("Origin: deb-local\nSuite: bookworm\n")

	inRelease, err := f.svc.Sign(t.Context(), rotating, release, false)
	if err != nil {
		t.Fatal(err)
	}

	detached, err := f.svc.Sign(t.Context(), rotating, release, true)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range rotating.KeyPairRefs() {
		key, _, err := f.keys.GPG(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}

		trusted := openpgp.EntityList{
			key,
		}

		block, _ := clearsign.Decode(inRelease)
		if block == nil {
			t.Fatal("InRelease does not decode")
		}

		if _, err := block.VerifySignature(trusted, nil); err != nil {
			t.Errorf("InRelease does not verify with %s alone: %v", name, err)
		}

		if _, err := openpgp.CheckArmoredDetachedSignature(
			trusted,
			bytes.NewReader(release),
			bytes.NewReader(detached),
			nil,
		); err != nil {
			t.Errorf("Release.gpg does not verify with %s alone: %v", name, err)
		}
	}
}

func BenchmarkDistributionBurst(b *testing.B) {
	f := newDebianFixture(b)

	for i := range 300 {
		f.deploy(b, fmt.Sprintf("package%03d", i), repository.Properties{
			PropDistribution: {
				"bookworm",
			},
		})
	}

	const parallel = 8

	for b.Loop() {
		f.advance(time.Hour)

		var wg sync.WaitGroup
		for range parallel {
			wg.Go(func() {
				if _, err := f.svc.Distribution(b.Context(), f.virtual, "bookworm"); err != nil {
					b.Error(err)
				}
			})
		}

		wg.Wait()
	}
}
