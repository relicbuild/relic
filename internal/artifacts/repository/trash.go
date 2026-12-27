package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"relic/internal/platform/database"
)

// TrashLayout names the trash repository and the properties recorded on the
// root of each trashed item.
type TrashLayout struct {
	Repository         string
	Time               string
	DeletedBy          string
	OriginalRepository string
	OriginalPath       string
}

// DefaultTrashLayout is Relic's own trash layout.
var DefaultTrashLayout = TrashLayout{
	Repository:         "relic-trash",
	Time:               "trash.time",
	DeletedBy:          "trash.deleted-by",
	OriginalRepository: "trash.original-repository",
	OriginalPath:       "trash.original-path",
}

// SetTrashLayout sets the trash repository and property names.
func (s *Service) SetTrashLayout(l TrashLayout) { s.trashLayout = l }

// TrashRepository is the name of the trash repository.
func (s *Service) TrashRepository() string { return s.trashLayout.Repository }

func (l TrashLayout) keys() []string {
	return []string{
		l.Time,
		l.DeletedBy,
		l.OriginalRepository,
		l.OriginalPath,
	}
}

func (l TrashLayout) entry(deleted time.Time, deletedBy, originalRepository, originalPath string) Properties {
	return Properties{
		l.Time: {
			strconv.FormatInt(deleted.UnixMilli(), 10),
		},
		l.DeletedBy: {
			deletedBy,
		},
		l.OriginalRepository: {
			originalRepository,
		},
		l.OriginalPath: {
			originalPath,
		},
	}
}

const asideSeparator = "~"

// trashedRepository is the repository whose deleted items a top folder of
// the trash can holds, also when they were set aside.
func trashedRepository(topFolder string) string {
	repository, _, _ := strings.Cut(topFolder, asideSeparator)

	return repository
}

// SetTrash enables the trash can for DeleteToTrash (on by default).
func (s *Service) SetTrash(enabled bool) { s.trashDisabled = !enabled }

// DeleteToTrash deletes an item the way a user delete does: into the trash
// can when it is enabled, permanently otherwise and for items already in
// the trash.
func (s *Service) DeleteToTrash(ctx context.Context, repoKey, path, user string) error {
	return s.DeleteToTrashChecked(ctx, repoKey, path, user, nil)
}

// DeleteToTrashChecked is DeleteToTrash refusing the whole delete when
// refuseFile returns an error for a file it would delete, checked in the
// transaction that moves them.
func (s *Service) DeleteToTrashChecked(
	ctx context.Context,
	repoKey, path, user string,
	refuseFile func(ctx context.Context, file Item) error,
) error {
	if refuseFile != nil {
		item, err := s.Stat(ctx, repoKey, path)
		if err != nil {
			return err
		}

		items, err := s.Subtree(ctx, item)
		if err != nil {
			return err
		}

		for _, it := range items {
			if it.IsFolder() {
				continue
			}

			if err := refuseFile(ctx, it); err != nil {
				return err
			}
		}
	}

	if s.trashDisabled || repoKey == s.trashLayout.Repository {
		return s.Delete(ctx, repoKey, path)
	}

	item, err := s.Stat(ctx, repoKey, path)
	if err != nil {
		return err
	}

	if item.Name == RootPath {
		if err := checkHolds(ctx, s.db, item.Repository, ""); err != nil {
			return err
		}

		kids, err := s.Children(ctx, item)
		if err != nil {
			return err
		}

		for _, k := range kids {
			if err := s.trash(ctx, k, user, refuseFile); err != nil {
				return err
			}
		}

		return nil
	}

	return s.trash(ctx, item, user, refuseFile)
}

func (s *Service) trash(
	ctx context.Context,
	item Item,
	user string,
	refuseFile func(context.Context, Item) error,
) error {
	if err := s.ensureTrashRepo(ctx); err != nil {
		return err
	}

	dest := item.Repository + "/" + item.Path()
	parent, name := SplitPath(dest)
	props := s.trashLayout.entry(s.now(), user, item.Repository, item.Path())

	move := CopyInput{
		Source:                item,
		DestinationRepository: s.trashLayout.Repository,
		DestinationPath:       dest,
		Move:                  true,
		User:                  user,
		RefuseFile:            refuseFile,
		merge:                 true,
		before: func(q database.Querier) error {
			return s.makeRoomInTrash(ctx, q, item, dest, user)
		},
		then: func(q database.Querier) error {
			trashed, err := q.GetItem(ctx, database.GetItemParams{
				RepoKey: s.trashLayout.Repository,
				Path:    parent,
				Name:    name,
			})
			if err != nil {
				return fmt.Errorf("find trash entry %s: %w", dest, err)
			}

			return setProperties(ctx, q, trashed.ID, props)
		},
	}

	batched, err := s.moveFilesInBatches(ctx, move)
	if batched {
		move.before = nil
	}

	if err == nil {
		err = s.Copy(ctx, move)
	}

	if err != nil {
		return fmt.Errorf("move %s/%s to the trash: %w", item.Repository, item.Path(), err)
	}

	s.publishDeleted(ctx, item)

	return nil
}

// trashOccupancy is what the trash can holds around the place of a new entry:
// when each entry was deleted, by path, and which places the new entry takes.
type trashOccupancy struct {
	service  *Service
	deleted  map[string]time.Time
	incoming map[string]Item
	user     string
}

// makeRoomInTrash sets aside the earlier entries that hold a place the trash
// entry of source at dest needs. Set aside, an entry keeps its content and
// where it came from in a folder of its own, <repository>~<deletion time>.
func (s *Service) makeRoomInTrash(ctx context.Context, q database.Querier, source Item, dest, user string) error {
	occupied, isFolder, err := s.occupiedTrashPath(ctx, q, dest)
	if err != nil || occupied == "" {
		return err
	}

	occupancy, err := s.trashOccupancyAround(ctx, q, source, dest, user)
	if err != nil {
		return err
	}

	if entry := occupancy.entryHolding(occupied); entry != "" {
		return occupancy.setAside(ctx, q, entry)
	}

	if !isFolder || !source.IsFolder() {
		return occupancy.setAside(ctx, q, occupied)
	}

	var moved []string

	for _, entry := range occupancy.entriesBelow(occupied) {
		if withinAny(entry, moved) || !occupancy.takes(entry) {
			continue
		}

		if err := occupancy.setAside(ctx, q, entry); err != nil {
			return err
		}

		moved = append(moved, entry)
	}

	return nil
}

// occupiedTrashPath returns the item in the trash at path, or the file above
// it that keeps it from being created.
func (s *Service) occupiedTrashPath(
	ctx context.Context,
	q database.Querier,
	path string,
) (occupied string, isFolder bool, err error) {
	segments := strings.Split(path, "/")
	for i := range segments {
		current := strings.Join(segments[:i+1], "/")

		row, found, err := s.trashRow(ctx, q, current)
		if err != nil || !found {
			return "", false, err
		}

		if current == path || row.Type != TypeFolder {
			return current, row.Type == TypeFolder, nil
		}
	}

	return "", false, nil
}

func (s *Service) trashRow(ctx context.Context, q database.Querier, path string) (database.Item, bool, error) {
	parent, name := SplitPath(path)

	row, err := q.GetItem(ctx, database.GetItemParams{
		RepoKey: s.trashLayout.Repository,
		Path:    parent,
		Name:    name,
	})
	if database.IsNoRows(err) {
		return database.Item{}, false, nil
	}

	if err != nil {
		return database.Item{}, false, fmt.Errorf("get trash item %s: %w", path, err)
	}

	return row, true, nil
}

func (s *Service) trashOccupancyAround(
	ctx context.Context,
	q database.Querier,
	source Item,
	dest, user string,
) (trashOccupancy, error) {
	rows, err := q.ListItemsWithProperty(
		ctx,
		database.ListItemsWithPropertyParams{
			RepoKey: s.trashLayout.Repository,
			Key:     s.trashLayout.Time,
		},
	)
	if err != nil {
		return trashOccupancy{}, fmt.Errorf("list trash: %w", err)
	}

	items, err := subtree(ctx, q, source)
	if err != nil {
		return trashOccupancy{}, err
	}

	occupancy := trashOccupancy{
		service:  s,
		deleted:  make(map[string]time.Time, len(rows)),
		incoming: make(map[string]Item, len(items)),
		user:     user,
	}

	for _, r := range rows {
		occupancy.deleted[domainItem(r.Item).Path()] = trashTime(r.PropertyValue)
	}

	for _, it := range items {
		occupancy.incoming[dest+strings.TrimPrefix(it.Path(), source.Path())] = it
	}

	return occupancy, nil
}

// entryHolding returns the closest entry at or above path, "" when none is.
func (o trashOccupancy) entryHolding(path string) string {
	for current := path; current != ""; {
		if _, ok := o.deleted[current]; ok {
			return current
		}

		cut := strings.LastIndex(current, "/")
		if cut < 0 {
			break
		}

		current = current[:cut]
	}

	return ""
}

func (o trashOccupancy) entriesBelow(folder string) []string {
	var below []string

	for entry := range o.deleted {
		if strings.HasPrefix(entry, folder+"/") {
			below = append(below, entry)
		}
	}

	slices.Sort(below)

	return below
}

// takes reports whether the new entry needs the place of path: it holds an
// item there, or a file above it.
func (o trashOccupancy) takes(path string) bool {
	if _, ok := o.incoming[path]; ok {
		return true
	}

	for i, c := range path {
		if c != '/' {
			continue
		}

		if above, ok := o.incoming[path[:i]]; ok && !above.IsFolder() {
			return true
		}
	}

	return false
}

// setAside moves the item at path out of the way, and puts the entries that
// were trashed on their own below it back when the new entry leaves their
// place free.
func (o trashOccupancy) setAside(ctx context.Context, q database.Querier, path string) error {
	if err := checkHolds(ctx, q, o.service.trashLayout.Repository, path); err != nil {
		return err
	}

	aside, err := o.vacantPlace(ctx, q, path)
	if err != nil {
		return err
	}

	if err := o.move(ctx, q, path, aside); err != nil {
		return err
	}

	if _, isEntry := o.deleted[path]; !isEntry {
		if err := o.recordAsEntry(ctx, q, path, aside); err != nil {
			return err
		}
	}

	var returned []string

	for _, entry := range o.entriesBelow(path) {
		if withinAny(entry, returned) || o.takes(entry) {
			continue
		}

		if err := o.move(ctx, q, aside+strings.TrimPrefix(entry, path), entry); err != nil {
			return err
		}

		returned = append(returned, entry)
	}

	return nil
}

func (o trashOccupancy) vacantPlace(ctx context.Context, q database.Querier, path string) (string, error) {
	deleted, ok := o.deleted[path]
	if !ok {
		deleted = o.service.now()
	}

	repository, rest, _ := strings.Cut(path, "/")
	repository = trashedRepository(repository)

	for milliseconds := deleted.UnixMilli(); ; milliseconds++ {
		folder := repository + asideSeparator + strconv.FormatInt(milliseconds, 10)

		_, found, err := o.service.trashRow(ctx, q, folder)
		if err != nil || !found {
			return folder + "/" + rest, err
		}
	}
}

func (o trashOccupancy) recordAsEntry(ctx context.Context, q database.Querier, path, aside string) error {
	row, found, err := o.service.trashRow(ctx, q, aside)
	if err != nil || !found {
		return err
	}

	repository, originalPath, _ := strings.Cut(path, "/")

	return setProperties(ctx, q, row.ID, o.service.trashLayout.entry(o.service.now(), o.user, repository, originalPath))
}

func (o trashOccupancy) move(ctx context.Context, q database.Querier, from, to string) error {
	parent, name := SplitPath(from)
	newParent, newName := SplitPath(to)

	if err := ensureFolders(ctx, q, o.service.trashLayout.Repository, newParent, o.user, o.service.now()); err != nil {
		return err
	}

	if err := q.RenameSubtree(
		ctx,
		database.RenameSubtreeParams{
			RepoKey:     o.service.trashLayout.Repository,
			Path:        parent,
			Name:        name,
			FullPath:    from,
			Prefix:      likePrefix(from),
			NewPath:     newParent,
			NewName:     newName,
			NewFullPath: to,
		},
	); err != nil {
		return fmt.Errorf("move trash item %s to %s: %w", from, to, err)
	}

	return nil
}

func withinAny(path string, folders []string) bool {
	return slices.ContainsFunc(folders, func(folder string) bool {
		return path == folder || strings.HasPrefix(path, folder+"/")
	})
}

// TrashEntry is one deleted item in the trash can.
type TrashEntry struct {
	Item               Item
	Deleted            time.Time
	DeletedBy          string
	OriginalRepository string
	OriginalPath       string
}

// TrashQuery selects trash can entries: Query matches the original place
// and the deleter, Kind is TypeFile or TypeFolder, and empty filters select
// everything.
type TrashQuery struct {
	Query              string
	OriginalRepository string
	DeletedBy          string
	Kind               string
	Skip               int
	Max                int
}

// TrashEntries lists a page of the trash can's entries, newest first, and
// counts the entries the query selects.
func (s *Service) TrashEntries(ctx context.Context, q TrashQuery) ([]TrashEntry, int64, error) {
	total, err := s.db.CountTrashEntries(
		ctx,
		database.CountTrashEntriesParams{
			TimeKey:               s.trashLayout.Time,
			RepoKey:               s.trashLayout.Repository,
			Kind:                  q.Kind,
			DeletedBy:             q.DeletedBy,
			DeletedByKey:          s.trashLayout.DeletedBy,
			OriginalRepository:    q.OriginalRepository,
			OriginalRepositoryKey: s.trashLayout.OriginalRepository,
			Query:                 q.Query,
		},
	)
	if err != nil {
		return nil, 0, fmt.Errorf("count trash: %w", err)
	}

	rows, err := s.db.ListTrashEntries(
		ctx,
		database.ListTrashEntriesParams{
			DeletedByKey:          s.trashLayout.DeletedBy,
			OriginalRepositoryKey: s.trashLayout.OriginalRepository,
			OriginalPathKey:       s.trashLayout.OriginalPath,
			TimeKey:               s.trashLayout.Time,
			RepoKey:               s.trashLayout.Repository,
			Kind:                  q.Kind,
			DeletedBy:             q.DeletedBy,
			OriginalRepository:    q.OriginalRepository,
			Query:                 q.Query,
			Skip:                  int32(min(q.Skip, math.MaxInt32)), //nolint:gosec // clamped
			MaxRows:               int32(min(q.Max, math.MaxInt32)),  //nolint:gosec // clamped
		},
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list trash: %w", err)
	}

	out := make([]TrashEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, TrashEntry{
			Item:               domainItem(r.Item),
			Deleted:            trashTime(r.Deleted),
			DeletedBy:          r.DeletedBy,
			OriginalRepository: r.OriginalRepository,
			OriginalPath:       r.OriginalPath,
		})
	}

	return out, total, nil
}

// TrashOriginalRepositories names every repository with entries in the
// trash can.
func (s *Service) TrashOriginalRepositories(ctx context.Context) ([]string, error) {
	return s.trashPropertyValues(ctx, s.trashLayout.OriginalRepository)
}

// TrashDeleters names every user with entries in the trash can.
func (s *Service) TrashDeleters(ctx context.Context) ([]string, error) {
	return s.trashPropertyValues(ctx, s.trashLayout.DeletedBy)
}

func (s *Service) trashPropertyValues(ctx context.Context, key string) ([]string, error) {
	values, err := s.db.ListTrashPropertyValues(
		ctx,
		database.ListTrashPropertyValuesParams{
			TimeKey: s.trashLayout.Time,
			Key:     key,
			RepoKey: s.trashLayout.Repository,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list trash property %s: %w", key, err)
	}

	return values, nil
}

func trashTime(milliseconds string) time.Time {
	ms, _ := strconv.ParseInt(milliseconds, 10, 64)

	return time.UnixMilli(ms).UTC()
}

// ErrNoRestoreTarget is returned when a trash entry has no recorded origin
// and no destination was given.
var ErrNoRestoreTarget = errors.New("no restore destination")

// RestoreFromTrash moves a trash entry (a path inside the trash can) back
// to toRepo/toPath, or to where it was deleted from when those are empty.
// It returns ErrConflict when a file it would restore is there already.
func (s *Service) RestoreFromTrash(ctx context.Context, trashPath, toRepo, toPath, user string) error {
	item, err := s.Stat(ctx, s.trashLayout.Repository, trashPath)
	if err != nil {
		return err
	}

	if toRepo == "" {
		props, err := s.Properties(ctx, item)
		if err != nil {
			return err
		}

		toRepo, toPath = first(props[s.trashLayout.OriginalRepository]), first(props[s.trashLayout.OriginalPath])
		if toRepo == "" {
			toRepo, toPath, _ = strings.Cut(item.Path(), "/")
			toRepo = trashedRepository(toRepo)
		}
	}

	if toRepo == "" || toPath == "" {
		return ErrNoRestoreTarget
	}

	if err := s.Copy(
		ctx,
		CopyInput{
			Source:                item,
			DestinationRepository: toRepo,
			DestinationPath:       toPath,
			Move:                  true,
			User:                  user,
			keepFiles:             true,
		},
	); err != nil {
		return err
	}

	restored, err := s.Stat(ctx, toRepo, toPath)
	if err != nil {
		return err
	}

	return s.DeleteProperties(ctx, restored, s.trashLayout.keys(), true)
}

// EmptyTrash deletes everything in the trash can.
func (s *Service) EmptyTrash(ctx context.Context) error {
	err := s.Delete(ctx, s.trashLayout.Repository, "")
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRepositoryNotFound) {
		return nil
	}

	return err
}

// PurgeTrash deletes trash entries deleted before cutoff and returns how
// many were removed.
func (s *Service) PurgeTrash(ctx context.Context, cutoff time.Time) (int, error) {
	rows, err := s.db.ListItemsWithProperty(
		ctx,
		database.ListItemsWithPropertyParams{
			RepoKey: s.trashLayout.Repository,
			Key:     s.trashLayout.Time,
		},
	)
	if err != nil {
		return 0, fmt.Errorf("list trash: %w", err)
	}

	var (
		expired []Item
		kept    []string
	)

	for _, r := range rows {
		item := domainItem(r.Item)
		if trashTime(r.PropertyValue).Before(cutoff) {
			expired = append(expired, item)
		} else {
			kept = append(kept, item.Path())
		}
	}

	n := 0

	for _, item := range expired {
		if err := s.purgeTrashEntry(ctx, item, kept); err != nil && !errors.Is(err, ErrNotFound) {
			return n, err
		}

		n++
	}

	return n, s.deleteEmptiedAsides(ctx)
}

// deleteEmptiedAsides deletes the folders of set aside entries that were
// restored, deleted or purged.
func (s *Service) deleteEmptiedAsides(ctx context.Context) error {
	root, err := s.Stat(ctx, s.trashLayout.Repository, "")
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRepositoryNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	topFolders, err := s.Children(ctx, root)
	if err != nil {
		return err
	}

	topFolders = slices.DeleteFunc(topFolders, func(folder Item) bool {
		return !strings.Contains(folder.Name, asideSeparator)
	})
	if len(topFolders) == 0 {
		return nil
	}

	rows, err := s.db.ListItemsWithProperty(
		ctx,
		database.ListItemsWithPropertyParams{
			RepoKey: s.trashLayout.Repository,
			Key:     s.trashLayout.Time,
		},
	)
	if err != nil {
		return fmt.Errorf("list trash: %w", err)
	}

	holding := map[string]bool{}

	for _, r := range rows {
		topFolder, _, _ := strings.Cut(domainItem(r.Item).Path(), "/")
		holding[topFolder] = true
	}

	for _, folder := range topFolders {
		if holding[folder.Name] {
			continue
		}

		if err := s.Delete(ctx, folder.Repository, folder.Path()); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}

	return nil
}

func (s *Service) purgeTrashEntry(ctx context.Context, entry Item, kept []string) error {
	nested := slices.ContainsFunc(kept, func(p string) bool {
		return strings.HasPrefix(p, entry.Path()+"/")
	})
	if !nested {
		return s.Delete(ctx, s.trashLayout.Repository, entry.Path())
	}

	if err := s.DeleteProperties(ctx, entry, s.trashLayout.keys(), false); err != nil {
		return err
	}

	return s.deleteAllBut(ctx, entry, kept)
}

func (s *Service) deleteAllBut(ctx context.Context, folder Item, kept []string) error {
	kids, err := s.Children(ctx, folder)
	if err != nil {
		return err
	}

	for _, k := range kids {
		p := k.Path()

		switch {
		case slices.Contains(kept, p):
		case slices.ContainsFunc(kept, func(keptPath string) bool {
			return strings.HasPrefix(keptPath, p+"/")
		}):
			if err := s.deleteAllBut(ctx, k, kept); err != nil {
				return err
			}
		default:
			if err := s.Delete(ctx, k.Repository, p); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}

	return nil
}

func (s *Service) ensureTrashRepo(ctx context.Context) error {
	if _, err := s.GetRepository(ctx, s.trashLayout.Repository); err == nil {
		return nil
	}

	r := Repository{
		Name:   s.trashLayout.Repository,
		Class:  ClassLocal,
		Format: FormatGeneric,
		Config: Config{
			Description: "Trash can",
		},
	}
	if err := s.CreateRepository(ctx, r); err != nil && !errors.Is(err, ErrRepositoryExists) {
		return err
	}

	return nil
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}

	return v[0]
}
