package debian

import (
	"context"
	"errors"
	"fmt"
	"time"

	"relic/internal/platform/database"
)

const (
	// maxReleaseLead is how far the Date of a new Release may be ahead of the clock.
	maxReleaseLead = 5 * time.Second
	// aptReleaseLead is how far ahead apt accepts a Date.
	aptReleaseLead = 10 * time.Second

	maxSupersededBuilds = 3
)

// storedRelease is the Release that a distribution had last: the digest of its content without the Date, and the Date.
type storedRelease struct {
	repository, distribution string
	digest                   string
	date                     time.Time
}

func (r storedRelease) filteredDate(digest string, modified time.Time) time.Time {
	if r.digest == digest || r.date.After(modified) {
		return r.date
	}

	return modified
}

// storedRelease returns the last Release of dist, without a digest and Date when there is none. A Date that apt refuses
// counts as none, so a clock that was set back does not hold a distribution up.
func (s *Service) storedRelease(ctx context.Context, repo, dist string) (storedRelease, error) {
	last := storedRelease{
		repository:   repo,
		distribution: dist,
	}

	row, err := s.db.GetDebianReleaseDate(ctx, database.GetDebianReleaseDateParams{
		RepoKey:      repo,
		Distribution: dist,
	})
	if errors.Is(database.NotFound(err), database.ErrNotFound) {
		return last, nil
	}

	if err != nil {
		return storedRelease{}, fmt.Errorf("release date of %s %s: %w", repo, dist, err)
	}

	if row.Date.After(s.now().Add(aptReleaseLead)) {
		return last, nil
	}

	last.digest, last.date = row.Digest, row.Date

	return last, nil
}

// releaseDate returns the Date of the Release with the given digest, whose lists were collected after before was read.
// Each new Release gets a later Date than the last one. No date means that the lists have to be collected again after
// wait: the Date would be too far ahead of the clock, or, with mayBeSuperseded, another request stored a Release since.
func (s *Service) releaseDate(
	ctx context.Context,
	before storedRelease,
	digest string,
	mayBeSuperseded bool,
) (date time.Time, wait time.Duration, err error) {
	if before.digest == digest {
		return before.date, 0, nil
	}

	key := "debian-release:" + before.repository + "\x00" + before.distribution

	err = s.db.WithLock(ctx, key, func() error {
		last, err := s.storedRelease(ctx, before.repository, before.distribution)
		if err != nil {
			return err
		}

		if last.digest == digest {
			date = last.date
			return nil
		}

		if mayBeSuperseded && (last.digest != before.digest || !last.date.Equal(before.date)) {
			return nil
		}

		now := s.now()

		next := now.UTC().Truncate(time.Second)
		if !next.After(last.date) {
			next = last.date.Add(time.Second)
		}

		if wait = next.Sub(now.Add(maxReleaseLead)); wait > 0 {
			return nil
		}

		if err := s.db.PutDebianReleaseDate(ctx, database.PutDebianReleaseDateParams{
			RepoKey:      before.repository,
			Distribution: before.distribution,
			Digest:       digest,
			Date:         next,
		}); err != nil {
			return fmt.Errorf("release date of %s %s: %w", before.repository, before.distribution, err)
		}

		date = next

		return nil
	})
	if err != nil {
		return time.Time{}, 0, err
	}

	return date, max(wait, 0), nil
}

func waitFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
