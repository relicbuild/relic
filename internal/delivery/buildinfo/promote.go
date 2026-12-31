package buildinfo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"uuid"

	"relic/internal/access/auth"
	"relic/internal/artifacts/repository"
	"relic/internal/platform/database"
	"relic/internal/platform/telemetry"
)

// Promotion copies or moves a run's files to a target repository and
// records a status on the run.
type Promotion struct {
	Status string
	// Comment is recorded with the status.
	Comment string
	// SourceRepository limits the files to one repository; empty for all.
	SourceRepository string
	// TargetRepository receives the files; empty to record a status only.
	TargetRepository string
	// Dependencies promotes the run's dependencies too.
	Dependencies bool
	// Copy keeps the files where they are; otherwise they move.
	Copy bool
	// FailFast stops at the first refused file instead of listing them all.
	FailFast bool
	// Partial promotes the files it can and reports the others; without it one
	// refused file refuses the promotion before anything is copied.
	Partial bool
	// DryRun reports what would happen and changes nothing.
	DryRun bool
	// Properties are set on the promoted files.
	Properties map[string][]string
}

// ItemCheck reports whether the caller may perform a on a stored item.
type ItemCheck func(item repository.Item, a auth.Action) bool

// AllowAll is an ItemCheck for callers already authorized for everything.
func AllowAll(repository.Item, auth.Action) bool { return true }

// Level is a report line's severity.
type Level string

// Report levels.
const (
	LevelInfo    Level = "info"
	LevelWarning Level = "warning"
	LevelError   Level = "error"
)

// Message is one line of a promotion report.
type Message struct {
	Level Level
	Text  string
}

var (
	errNotPermitted         = fmt.Errorf("%w", repository.ErrForbidden)
	errOverwriteNeedsDelete = fmt.Errorf("%w: overwriting needs delete permission", errNotPermitted)
)

// Promote copies or moves a build's artifacts (and optionally dependencies)
// to the target repository, sets properties on them, and records the status.
func (s *Service) Promote(
	ctx context.Context,
	project, name, number string,
	req Promotion,
	user string,
	check ItemCheck,
) (_ []Message, err error) {
	ctx, done := telemetry.Operation(ctx, "build.Promote", func(err error) {
		telemetry.Promoted("build", err)
	})
	defer func() {
		done(err)
	}()

	b, err := s.run(ctx, project, name, number)
	if err != nil {
		return nil, err
	}

	if req.TargetRepository == "" && req.Status == "" {
		return nil, fmt.Errorf("%w: targetRepo or status is required", ErrInvalid)
	}

	var report promotionReport

	if req.TargetRepository != "" {
		report, err = s.promoteFiles(ctx, b, req, user, check)
		if err != nil {
			return report.messages, err
		}
	}

	if req.DryRun || report.isRefused() {
		return report.messages, nil
	}

	status := req.Status
	if status == "" {
		status = "promoted"
	}

	err = s.db.InsertBuildPromotion(ctx, database.InsertBuildPromotionParams{
		ID:         uuid.NewV7(),
		BuildID:    b.ID,
		Status:     status,
		Comment:    req.Comment,
		Repository: req.TargetRepository,
		UserName:   user,
		Created:    s.now(),
	})
	if err != nil {
		return report.messages, fmt.Errorf("record promotion: %w", err)
	}

	return report.messages, nil
}

func (s *Service) promoteFiles(
	ctx context.Context,
	b database.Build,
	req Promotion,
	user string,
	check ItemCheck,
) (promotionReport, error) {
	if _, err := s.repos.GetRepository(ctx, req.TargetRepository); err != nil {
		return promotionReport{}, err
	}

	stored, err := s.buildFiles(ctx, b, itemQuery{
		sourceRepository: req.SourceRepository,
		dependencies:     req.Dependencies,
	})
	if err != nil {
		return promotionReport{}, err
	}

	items := slices.DeleteFunc(stored.items, func(it repository.Item) bool {
		return it.Repository == req.TargetRepository
	})
	report := promotionReport{
		files: len(items),
	}

	if req.SourceRepository == "" {
		report.files += len(stored.missing)

		for _, artifact := range stored.missing {
			report.refuse(req, artifact, repository.ErrNotFound)
		}
	}

	if req.SourceRepository != "" && len(stored.items) == 0 && len(stored.missing) > 0 {
		inTarget, err := s.buildFiles(ctx, b, itemQuery{
			sourceRepository: req.TargetRepository,
		})
		if err != nil {
			return report, err
		}

		if len(inTarget.missing) > 0 {
			return report.withoutSource(req)
		}
	}

	copies, err := s.promotableFiles(ctx, items, req, user, check, &report)
	if err != nil {
		return report, err
	}

	switch {
	case req.DryRun:
		for _, in := range copies {
			report.promoted(req, in.Source)
		}

		return report, nil
	case req.Partial:
		err := s.promoteEach(ctx, copies, req, &report)

		return report, err
	case report.refused > 0:
		return report, report.refusal()
	case len(copies) == 0:
		return report, nil
	}

	if err := s.repos.CopyAll(ctx, copies); err != nil {
		return report, fmt.Errorf("promote to %s: %w", req.TargetRepository, err)
	}

	for _, in := range copies {
		report.promoted(req, in.Source)

		if err := s.setPromotionProperties(ctx, in.Source, req); err != nil {
			return report, err
		}
	}

	return report, nil
}

func (s *Service) promotableFiles(
	ctx context.Context,
	items []repository.Item,
	req Promotion,
	user string,
	check ItemCheck,
	report *promotionReport,
) ([]repository.CopyInput, error) {
	copies := make([]repository.CopyInput, 0, len(items))

	for _, it := range items {
		if req.FailFast && report.refused > 0 {
			break
		}

		in := repository.CopyInput{
			Source:                it,
			DestinationRepository: req.TargetRepository,
			DestinationPath:       it.Path(),
			Move:                  !req.Copy,
			User:                  user,
			RefuseFile:            s.refuseFile,
			RefuseOverwrite: func(_ context.Context, existing repository.Item) error {
				if check(existing, auth.ActionDelete) {
					return nil
				}

				return errOverwriteNeedsDelete
			},
		}

		err := req.permitted(it, check)
		if err == nil {
			trial := in
			trial.DryRun = true
			err = s.repos.Copy(ctx, trial)
		}

		switch {
		case err == nil:
			copies = append(copies, in)
		case refusesFile(err):
			report.refuse(req, storedPath(it), err)
		default:
			return nil, fmt.Errorf("check %s: %w", storedPath(it), err)
		}
	}

	return copies, nil
}

func (s *Service) promoteEach(
	ctx context.Context,
	copies []repository.CopyInput,
	req Promotion,
	report *promotionReport,
) error {
	for _, in := range copies {
		err := s.repos.Copy(ctx, in)
		if err == nil {
			err = s.setPromotionProperties(ctx, in.Source, req)
		}

		switch {
		case err == nil:
			report.promoted(req, in.Source)
		case refusesFile(err):
			report.refuse(req, storedPath(in.Source), err)
		default:
			return fmt.Errorf("promote %s: %w", storedPath(in.Source), err)
		}
	}

	return nil
}

func (s *Service) setPromotionProperties(ctx context.Context, source repository.Item, req Promotion) error {
	if len(req.Properties) == 0 {
		return nil
	}

	promoted, err := s.repos.Stat(ctx, req.TargetRepository, source.Path())
	if err != nil {
		return err
	}

	return s.repos.SetProperties(ctx, promoted, repository.Properties(req.Properties), false)
}

func (req Promotion) permitted(it repository.Item, check ItemCheck) error {
	target := repository.Item{
		Repository: req.TargetRepository,
		Parent:     it.Parent,
		Name:       it.Name,
	}

	switch {
	case !check(it, auth.ActionRead):
		return fmt.Errorf("%w: no read permission", errNotPermitted)
	case !req.Copy && !check(it, auth.ActionDelete):
		return fmt.Errorf("%w: moving needs delete permission", errNotPermitted)
	case !check(target, auth.ActionWrite):
		return fmt.Errorf("%w: no write permission on %s", errNotPermitted, storedPath(target))
	}

	return nil
}

func storedPath(it repository.Item) string { return it.Repository + "/" + it.Path() }

var fileRefusals = []error{
	repository.ErrForbidden,
	repository.ErrNotFound,
	repository.ErrConflict,
	repository.ErrFileExists,
	repository.ErrHeld,
	repository.ErrImmutable,
	repository.ErrInvalidPath,
	repository.ErrInvalidProperty,
	repository.ErrNotLocal,
	repository.ErrQuotaExceeded,
	repository.ErrSelfCopy,
	repository.ErrTooLarge,
}

func refusesFile(err error) bool {
	return slices.ContainsFunc(fileRefusals, func(refusal error) bool {
		return errors.Is(err, refusal)
	})
}

type promotionReport struct {
	messages     []Message
	files        int
	refused      int
	copied       int
	firstRefusal error
}

func (r *promotionReport) refuse(req Promotion, file string, err error) {
	if r.refused == 0 {
		r.firstRefusal = fmt.Errorf("%s: %w", file, err)
	}

	r.refused++

	message := Message{
		Level: LevelError,
		Text:  fmt.Sprintf("cannot promote %s: %v", file, err),
	}
	if req.Partial && (errors.Is(err, errNotPermitted) || errors.Is(err, repository.ErrNotFound)) {
		message = Message{
			Level: LevelWarning,
			Text:  fmt.Sprintf("skipped %s: %v", file, err),
		}
	}

	r.messages = append(r.messages, message)
}

func (r promotionReport) withoutSource(req Promotion) (promotionReport, error) {
	err := fmt.Errorf("%w: %s", ErrNoArtifactInSource, req.SourceRepository)
	level := LevelError

	if req.Partial {
		level = LevelWarning
	}

	r.refused++
	r.messages = append(r.messages, Message{
		Level: level,
		Text:  err.Error(),
	})

	if req.DryRun || req.Partial {
		return r, nil
	}

	return r, err
}

func (r *promotionReport) promoted(req Promotion, source repository.Item) {
	r.copied++
	r.messages = append(r.messages, Message{
		Level: LevelInfo,
		Text: fmt.Sprintf(
			"%s %s to %s/%s",
			promotionVerb(req),
			storedPath(source),
			req.TargetRepository,
			source.Path(),
		),
	})
}

func (r *promotionReport) isRefused() bool { return r.refused > 0 && r.copied == 0 }

func (r *promotionReport) refusal() error {
	return fmt.Errorf(
		"nothing was promoted, %d of %d files cannot be: %w",
		r.refused,
		r.files,
		r.firstRefusal,
	)
}

func promotionVerb(req Promotion) string {
	switch {
	case req.DryRun && req.Copy:
		return "would copy"
	case req.DryRun:
		return "would move"
	case req.Copy:
		return "copied"
	default:
		return "moved"
	}
}

// itemQuery selects the stored files of a build run.
type itemQuery struct {
	// sourceRepository limits the files to one repository; empty for all.
	sourceRepository string
	// dependencies adds the run's dependencies to its artifacts.
	dependencies bool
	// recordedOnly keeps only files carrying the run's build properties or
	// stored at a recorded path, and none tagged with another run.
	recordedOnly bool
}

// recordedFile is a file a build run lists: its content and, for an
// artifact, the path it was deployed to.
type recordedFile struct {
	sha1 string
	path string
	name string
}

type buildFiles struct {
	items   []repository.Item
	missing []string
}

// match says how surely a stored file is one a build run recorded.
type match int

const (
	matchContent match = iota
	matchBuildName
	matchPath
	matchBuildRun
)

func (s *Service) buildFiles(ctx context.Context, b database.Build, query itemQuery) (buildFiles, error) {
	arts, err := s.db.ListBuildArtifacts(ctx, b.ID)
	if err != nil {
		return buildFiles{}, fmt.Errorf("list build artifacts: %w", err)
	}

	files := make([]recordedFile, 0, len(arts))
	for _, a := range arts {
		files = append(files, recordedFile{
			sha1: a.Sha1,
			path: a.Path,
			name: a.Name,
		})
	}

	items, err := s.recordedItems(ctx, b, files, query, true)
	if err != nil {
		return buildFiles{}, err
	}

	found := buildFiles{
		items:   items,
		missing: missingFiles(files, items),
	}
	if !query.dependencies {
		return found, nil
	}

	deps, err := s.db.ListBuildDependencies(ctx, b.ID)
	if err != nil {
		return buildFiles{}, fmt.Errorf("list build dependencies: %w", err)
	}

	depFiles := make([]recordedFile, 0, len(deps))
	for _, d := range deps {
		depFiles = append(depFiles, recordedFile{
			sha1: d.Sha1,
		})
	}

	depItems, err := s.recordedItems(ctx, b, depFiles, query, false)
	if err != nil {
		return buildFiles{}, err
	}

	for _, dependency := range depItems {
		if !slices.ContainsFunc(items, func(it repository.Item) bool {
			return it.ID == dependency.ID
		}) {
			found.items = append(found.items, dependency)
		}
	}

	return found, nil
}

func missingFiles(files []recordedFile, items []repository.Item) []string {
	stored := make(map[string]bool, len(items))
	for _, it := range items {
		stored[it.Checksums.SHA1] = true
	}

	var missing []string

	for _, f := range files {
		if name := cmp.Or(f.path, f.name); !stored[f.sha1] && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}

	return missing
}

func (s *Service) recordedItems(
	ctx context.Context,
	b database.Build,
	files []recordedFile,
	query itemQuery,
	all bool,
) ([]repository.Item, error) {
	if len(files) == 0 {
		return nil, nil
	}

	sha1s := make([]string, 0, len(files))
	paths := map[string][]string{}

	for _, f := range files {
		sha1s = append(sha1s, f.sha1)
		if f.path != "" {
			paths[f.sha1] = append(paths[f.sha1], f.path)
		}
	}

	excludedFormats := make([]string, 0, len(repository.OwnFormats))
	for _, f := range repository.OwnFormats {
		excludedFormats = append(excludedFormats, string(f))
	}

	rows, err := s.db.FindItemsBySHA1(
		ctx,
		database.FindItemsBySHA1Params{
			BuildName:       b.Name,
			BuildNumber:     b.Number,
			Sha1s:           sha1s,
			SourceRepo:      query.sourceRepository,
			ExcludedFormats: excludedFormats,
			TrashRepository: s.repos.TrashRepository(),
		},
	)
	if err != nil {
		return nil, fmt.Errorf("find build items: %w", err)
	}

	type ranked struct {
		match match
		items []database.Item
	}

	best := map[string]*ranked{}

	var order []string

	for _, r := range rows {
		sha := *r.Item.Sha1
		m := matchContent

		switch {
		case r.HasBuildName && r.HasBuildNumber:
			m = matchBuildRun
		case recordedAt(paths[sha], r.Item.RepoKey, repository.JoinPath(r.Item.Path, r.Item.Name)):
			m = matchPath
		case r.HasBuildName:
			m = matchBuildName
		}

		if query.recordedOnly && (m < matchPath || r.HasOtherBuild) {
			continue
		}

		t, ok := best[sha]
		switch {
		case !ok:
			best[sha] = &ranked{
				match: m,
				items: []database.Item{
					r.Item,
				},
			}
			order = append(order, sha)
		case m > t.match:
			t.match, t.items = m, []database.Item{
				r.Item,
			}
		case m == t.match && all && m > matchContent:
			t.items = append(t.items, r.Item)
		}
	}

	var out []repository.Item

	for _, sha := range order {
		for _, it := range best[sha].items {
			stat, err := s.repos.Stat(ctx, it.RepoKey, repository.JoinPath(it.Path, it.Name))
			if err != nil {
				return nil, err
			}

			out = append(out, stat)
		}
	}

	return out, nil
}

// recordedAt reports whether the file at path in repoKey is at one of the
// recorded paths, which name the file inside its repository or start with the
// repository.
func recordedAt(paths []string, repoKey, path string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return p == path || p == repoKey+"/"+path
	})
}

// Artifacts returns the stored files of a build's artifacts.
func (s *Service) Artifacts(
	ctx context.Context,
	project, name, number string,
	check ItemCheck,
) ([]repository.Item, error) {
	b, err := s.run(ctx, project, name, number)
	if err != nil {
		return nil, err
	}

	stored, err := s.buildFiles(ctx, b, itemQuery{})
	if err != nil {
		return nil, err
	}

	var out []repository.Item

	for _, it := range stored.items {
		if check(it, auth.ActionRead) {
			out = append(out, it)
		}
	}

	return out, nil
}

// Retention says which runs of a build to keep.
type Retention struct {
	// MaxRuns keeps at most this many runs, newest first; 0 keeps any number.
	MaxRuns int
	// MinStarted discards runs started before it; zero keeps runs of any age.
	MinStarted time.Time
	// Keep lists run numbers that are never discarded.
	Keep []string
	// DeleteArtifacts deletes the discarded runs' artifacts too.
	DeleteArtifacts bool
}

// Discard applies a retention policy to a build's runs.
func (s *Service) Discard(ctx context.Context, project, name string, req Retention, check ItemCheck) error {
	if req.MaxRuns < 0 {
		return fmt.Errorf("%w: the maximum number of runs cannot be negative", ErrInvalid)
	}

	runs, err := s.db.ListBuildRuns(ctx, database.ListBuildRunsParams{
		Project: project,
		Name:    name,
	})
	if err != nil {
		return fmt.Errorf("list runs of %s: %w", name, err)
	}

	var doomed, kept []database.ListBuildRunsRow

	for _, r := range runs {
		switch {
		case contains(req.Keep, r.Number):
		case req.MaxRuns > 0 && len(kept) >= req.MaxRuns, !req.MinStarted.IsZero() && r.Started.Before(req.MinStarted):
			doomed = append(doomed, r)
			continue
		}

		kept = append(kept, r)
	}

	return s.deleteRuns(ctx, project, name, doomed, kept, req.DeleteArtifacts, check)
}

// Delete removes the given build numbers, or every run when all is set.
func (s *Service) Delete(
	ctx context.Context,
	project, name string,
	numbers []string,
	all, deleteArtifacts bool,
	check ItemCheck,
) error {
	runs, err := s.db.ListBuildRuns(ctx, database.ListBuildRunsParams{
		Project: project,
		Name:    name,
	})
	if err != nil {
		return fmt.Errorf("list runs of %s: %w", name, err)
	}

	var doomed, kept []database.ListBuildRunsRow

	for _, r := range runs {
		if all || contains(numbers, r.Number) {
			doomed = append(doomed, r)
		} else {
			kept = append(kept, r)
		}
	}

	if len(doomed) == 0 {
		return ErrNotFound
	}

	return s.deleteRuns(ctx, project, name, doomed, kept, deleteArtifacts, check)
}

func (s *Service) deleteRuns(
	ctx context.Context,
	project, name string,
	doomed, kept []database.ListBuildRunsRow,
	deleteArtifacts bool,
	check ItemCheck,
) error {
	var keptFiles []runFiles

	if deleteArtifacts && len(doomed) > 0 {
		var err error
		if keptFiles, err = s.recordedFiles(ctx, kept); err != nil {
			return err
		}
	}

	ids := make([]uuid.UUID, 0, len(doomed))
	for _, r := range doomed {
		if err := s.deleteRunFiles(ctx, project, name, r, keptFiles, deleteArtifacts, check); err != nil {
			return errors.Join(err, s.deleteBuildRows(ctx, ids))
		}

		ids = append(ids, r.ID)
	}

	return s.deleteBuildRows(ctx, ids)
}

func (s *Service) deleteRunFiles(
	ctx context.Context,
	project, name string,
	r database.ListBuildRunsRow,
	kept []runFiles,
	deleteArtifacts bool,
	check ItemCheck,
) error {
	if deleteArtifacts {
		stored, err := s.buildFiles(ctx, database.Build{
			ID:      r.ID,
			Project: project,
			Name:    name,
			Number:  r.Number,
			Started: r.Started,
		}, itemQuery{
			recordedOnly: true,
		})
		if err != nil {
			return err
		}

		for _, it := range stored.items {
			if slices.ContainsFunc(kept, func(f runFiles) bool {
				return f.records(it, r.Number)
			}) {
				continue
			}

			if !check(it, auth.ActionDelete) {
				s.log.InfoContext(
					ctx,
					"build artifact kept: no delete permission",
					"build",
					name,
					"repo",
					it.Repository,
					"path",
					it.Path(),
				)

				continue
			}

			if err := s.repos.Delete(ctx, it.Repository, it.Path()); err != nil &&
				!errors.Is(err, repository.ErrNotFound) {
				return err
			}
		}
	}

	err := s.repos.Delete(ctx, s.Repository(project), s.format.Path(name, r.Number, r.Started))
	if err != nil && !errors.Is(err, repository.ErrNotFound) && !errors.Is(err, repository.ErrRepositoryNotFound) {
		return fmt.Errorf("delete build-info file: %w", err)
	}

	return nil
}

type runFiles struct {
	number      string
	pathsBySHA1 map[string][]string
}

func (f runFiles) records(it repository.Item, number string) bool {
	paths, hasContent := f.pathsBySHA1[it.Checksums.SHA1]

	return hasContent && (f.number == number || recordedAt(paths, it.Repository, it.Path()))
}

func (s *Service) recordedFiles(ctx context.Context, runs []database.ListBuildRunsRow) ([]runFiles, error) {
	files := make([]runFiles, 0, len(runs))

	for _, r := range runs {
		artifacts, err := s.db.ListBuildArtifacts(ctx, r.ID)
		if err != nil {
			return nil, fmt.Errorf("list build artifacts: %w", err)
		}

		pathsBySHA1 := map[string][]string{}
		for _, a := range artifacts {
			pathsBySHA1[a.Sha1] = append(pathsBySHA1[a.Sha1], a.Path)
		}

		files = append(files, runFiles{
			number:      r.Number,
			pathsBySHA1: pathsBySHA1,
		})
	}

	return files, nil
}

func (s *Service) deleteBuildRows(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}

	if err := s.db.DeleteBuilds(ctx, ids); err != nil {
		return fmt.Errorf("delete builds: %w", err)
	}

	return nil
}

func contains(list []string, v string) bool {
	return slices.Contains(list, v)
}

// Items returns the stored files for a build run's artifacts and, with
// withDeps, its dependencies. It fails with ErrArtifactNotStored when no
// repository holds an artifact.
func (s *Service) Items(ctx context.Context, project, name, number string, withDeps bool) ([]repository.Item, error) {
	b, err := s.run(ctx, project, name, number)
	if err != nil {
		return nil, err
	}

	stored, err := s.buildFiles(ctx, b, itemQuery{
		dependencies: withDeps,
	})
	if err != nil {
		return nil, err
	}

	if len(stored.missing) > 0 {
		return nil, fmt.Errorf("%s of build %s/%s: %w", stored.missing[0], name, number, ErrArtifactNotStored)
	}

	return stored.items, nil
}
