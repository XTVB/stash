package file

import (
	"context"
	"fmt"

	"github.com/stashapp/stash/pkg/models"
)

// This file holds the bulk fast path of the scanner. ScanFile and ScanFolder
// query the database once (or more) per entry, which dominates the cost of
// re-scanning a library where nearly everything is unchanged. The functions
// here load the database state of a whole directory in a couple of queries,
// so that entries which need no work can be recognised in memory.
//
// The fast path only ever decides that an entry needs nothing done. Anything
// else - new, changed, renamed, missing metadata, or simply not understood -
// is left to ScanFile/ScanFolder, which remain the single implementation of
// what a scan does to an entry.

// FolderScopedFilter is optionally implemented by a Filter used in
// Scanner.HandlerRequiredFilters. It lets the filter answer for all of the
// files in a folder from state loaded in bulk, instead of querying per file.
type FolderScopedFilter interface {
	Filter

	// ForFolder returns a Filter for the files directly within folder. For
	// every such file, the returned filter must accept the file whenever the
	// receiver would. It may accept more: a file it accepts is passed to the
	// receiver for the final decision.
	ForFolder(ctx context.Context, folder *models.Folder) (Filter, error)
}

// MissingFingerprintChecker is optionally implemented by a
// FingerprintCalculator. Without it, the scanner cannot tell whether an
// unchanged file is missing a fingerprint without calling
// CalculateFingerprints, so unchanged files are not skipped in bulk.
type MissingFingerprintChecker interface {
	// IsMissingFingerprints returns true if CalculateFingerprints, called
	// with useExisting set, would calculate a fingerprint for the file
	// rather than reuse the ones it already has.
	IsMissingFingerprints(f *models.BaseFile) bool
}

// FolderSnapshot is the database state of the files directly within a folder,
// as loaded by Scanner.SnapshotFolder.
type FolderSnapshot struct {
	scanner *Scanner
	folder  *models.Folder

	// files is keyed by basename
	files map[string]models.File

	handlerRequired []Filter
	// handlerRequiredDB is true if any of handlerRequired queries the database
	handlerRequiredDB bool

	checker MissingFingerprintChecker
}

// SnapshotFolder loads the files the database holds for folder. It returns
// nil if unchanged files cannot be recognised in bulk with this scanner's
// configuration, in which case every file must go through ScanFile.
func (s *Scanner) SnapshotFolder(ctx context.Context, folder *models.Folder) (*FolderSnapshot, error) {
	// a forced rescan processes every file
	if s.Rescan {
		return nil, nil
	}

	// with no filters, the handlers are run for every file
	if len(s.HandlerRequiredFilters) == 0 {
		return nil, nil
	}

	checker, ok := s.FingerprintCalculator.(MissingFingerprintChecker)
	if !ok {
		return nil, nil
	}

	ret := &FolderSnapshot{
		scanner: s,
		folder:  folder,
		checker: checker,
	}

	// these are short reads, made once per directory. Cancellation is checked
	// between directories instead: a cancellable context makes the database
	// driver start a goroutine for every row it reads.
	ctx = context.WithoutCancel(ctx)

	if err := s.Repository.WithDB(ctx, func(ctx context.Context) error {
		files, err := s.Repository.File.FindByFolderID(ctx, folder.ID)
		if err != nil {
			return fmt.Errorf("getting files in folder %q: %w", folder.Path, err)
		}

		if len(files) == 0 {
			// nothing can be unchanged, so the filters won't be asked
			return nil
		}

		ret.files = make(map[string]models.File, len(files))
		for _, f := range files {
			ret.files[f.Base().Basename] = f
		}

		for _, filter := range s.HandlerRequiredFilters {
			scoped, ok := filter.(FolderScopedFilter)
			if !ok {
				// answers per file, using the database
				ret.handlerRequired = append(ret.handlerRequired, filter)
				ret.handlerRequiredDB = true
				continue
			}

			f, err := scoped.ForFolder(ctx, folder)
			if err != nil {
				return fmt.Errorf("loading handler state for folder %q: %w", folder.Path, err)
			}

			ret.handlerRequired = append(ret.handlerRequired, f)
		}

		return nil
	}); err != nil {
		return nil, err
	}

	return ret, nil
}

// Unchanged returns the existing file for f if ScanFile would find that it is
// unchanged and has nothing to do for it. It returns false if f must be
// passed to ScanFile.
//
// The conditions mirror the path through ScanFile, onExistingFile and
// onUnchangedFile that makes no changes and returns a result with only File
// set.
func (snap *FolderSnapshot) Unchanged(ctx context.Context, f ScannedFile) (models.File, bool) {
	s := snap.scanner

	// zip contents are scanned as part of their zip file
	if f.ZipFileID != nil {
		return nil, false
	}

	existing, found := snap.files[f.Basename]
	if !found {
		// new, renamed, or stored under a different case or normalisation
		return nil, false
	}

	base := existing.Base()

	// ScanFile finds the existing file by its full path
	if base.Path != f.Path {
		return nil, false
	}

	// see onExistingFile
	if !f.ModTime.Equal(base.ModTime) || base.Basename != f.Basename {
		return nil, false
	}

	// see onUnchangedFile
	if base.MissingSince != nil {
		return nil, false
	}

	if s.isMissingMetadata(ctx, f, existing) {
		return nil, false
	}

	if snap.checker.IsMissingFingerprints(base) {
		return nil, false
	}

	if snap.isHandlerRequired(ctx, existing) {
		return nil, false
	}

	return existing, true
}

func (snap *FolderSnapshot) isHandlerRequired(ctx context.Context, existing models.File) bool {
	accept := func(ctx context.Context) bool {
		for _, filter := range snap.handlerRequired {
			if filter.Accept(ctx, existing) {
				return true
			}
		}

		return false
	}

	if !snap.handlerRequiredDB {
		return accept(ctx)
	}

	// if the database is unavailable, leave the file to ScanFile
	ret := true
	_ = snap.scanner.Repository.WithDB(ctx, func(ctx context.Context) error {
		ret = accept(ctx)
		return nil
	})

	return ret
}

// SubFolders returns the folders the database holds directly under parent,
// keyed by path.
func (s *Scanner) SubFolders(ctx context.Context, parent *models.Folder) (map[string]*models.Folder, error) {
	var ret map[string]*models.Folder

	// see SnapshotFolder
	ctx = context.WithoutCancel(ctx)

	if err := s.Repository.WithDB(ctx, func(ctx context.Context) error {
		folders, err := s.Repository.Folder.FindByParentFolderID(ctx, parent.ID)
		if err != nil {
			return fmt.Errorf("getting sub-folders of %q: %w", parent.Path, err)
		}

		ret = make(map[string]*models.Folder, len(folders))
		for _, f := range folders {
			ret[f.Path] = f
		}

		return nil
	}); err != nil {
		return nil, err
	}

	return ret, nil
}

// UnchangedFolder returns true if ScanFolder would find existing to be the
// entry for the scanned folder f, and would make no changes to it. The caller
// must have found existing by f's path. If it returns false, f must be passed
// to ScanFolder.
//
// The conditions mirror onExistingFolder.
func (s *Scanner) UnchangedFolder(f ScannedFile, existing *models.Folder) bool {
	if f.ZipFileID != nil || existing.ZipFileID != nil {
		return false
	}

	if existing.Path != f.Path {
		return false
	}

	if existing.MissingSince != nil {
		return false
	}

	if !f.ModTime.Equal(existing.ModTime) {
		return false
	}

	if existing.ParentFolderID == nil && !s.isRootPath(existing.Path) {
		return false
	}

	// as ScanFolder does for a folder it has handled
	s.folderPathToID.Store(existing.Path, existing.ID)

	return true
}
