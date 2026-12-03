package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/remeh/sizedwaitgroup"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
)

// Verifier scans through stored file and folder instances and marks missing those that are no longer present on disk.
type Verifier struct {
	FS         models.FS
	Repository Repository

	PurgeHandlers []PurgeHandler
	TrashPath     string

	// Parallelism is the number of files and folders that are checked for
	// on the filesystem at the same time. They are checked one at a time,
	// in order, if it is less than 2.
	Parallelism int
}

// entryInfo is the result of getting the info for a file or folder from the
// filesystem.
type entryInfo struct {
	info fs.FileInfo
	err  error

	// accepted is the result of the path filter for a file that exists. It
	// is not set for folders.
	accepted bool
}

// entryInfos gets the info for each of n entries, using get, which must be
// safe to call concurrently. It returns nil if the context is cancelled.
//
// Getting the info is the part of verifying a file that waits on the
// filesystem, and nothing else about verifying depends on the order that it
// happens in. Everything that is done with the results is done in order.
func (s *Verifier) entryInfos(ctx context.Context, n int, get func(i int) entryInfo) []entryInfo {
	ret := make([]entryInfo, n)

	wg := sizedwaitgroup.New(max(1, s.Parallelism))
	for i := range ret {
		if ctx.Err() != nil {
			break
		}

		wg.Add()
		go func() {
			defer wg.Done()
			ret[i] = get(i)
		}()
	}

	wg.Wait()

	if ctx.Err() != nil {
		return nil
	}

	return ret
}

type missingFileFn func(ctx context.Context, f models.File) (processed bool, err error)
type missingFolderFn func(ctx context.Context, f *models.Folder) (processed bool, err error)

type verifyJob struct {
	*Verifier
	purger purger

	progress *job.Progress
	options  VerifyOptions

	toDelete deleteSet

	missingFileHandler   missingFileFn
	missingFolderHandler missingFolderFn
}

// VerifyOptions provides options for verifying files.
type VerifyOptions struct {
	Paths []string

	// IgnoreZipFileContents will skip checking the contents of zip files when determining whether to verify a file.
	// This can significantly speed up the verify process, but will potentially miss removed files within zip files.
	// Where users do not modify zip files contents directly, this should be safe to use.
	IgnoreZipFileContents bool

	// DryRun indicates if this is a dry run. A dry run will not make any changes and will only log what would have been done.
	DryRun bool

	// PurgeMissing indicates if missing files should be purged. If true, missing files will be deleted from the database and any associated objects will be deleted as well.
	// No effect if DryRun is true.
	PurgeMissing bool

	// PathFilter are used to determine if a file should be included.
	// Excluded files are marked for cleaning.
	// It must be safe for concurrent use.
	PathFilter PathFilter
}

// Verify starts the verify process.
func (s *Verifier) Verify(ctx context.Context, options VerifyOptions, progress *job.Progress) {
	j := &verifyJob{
		Verifier: s,
		purger:   purger{Repository: s.Repository, PurgeHandlers: s.PurgeHandlers, TrashPath: s.TrashPath},
		progress: progress,
		options:  options,
	}

	if err := j.execute(ctx); err != nil {
		logger.Errorf("error verifying files: %v", err)
		return
	}
}

type fileOrFolder struct {
	fileID   models.FileID
	folderID models.FolderID
}

type deleteSet struct {
	orderedList []fileOrFolder
	fileIDSet   map[models.FileID]string

	folderIDSet map[models.FolderID]string
}

func newDeleteSet() deleteSet {
	return deleteSet{
		fileIDSet:   make(map[models.FileID]string),
		folderIDSet: make(map[models.FolderID]string),
	}
}

func (s *deleteSet) add(id models.FileID, path string) {
	if _, ok := s.fileIDSet[id]; !ok {
		s.orderedList = append(s.orderedList, fileOrFolder{fileID: id})
		s.fileIDSet[id] = path
	}
}

func (s *deleteSet) has(id models.FileID) bool {
	_, ok := s.fileIDSet[id]
	return ok
}

func (s *deleteSet) addFolder(id models.FolderID, path string) {
	if _, ok := s.folderIDSet[id]; !ok {
		s.orderedList = append(s.orderedList, fileOrFolder{folderID: id})
		s.folderIDSet[id] = path
	}
}

func (s *deleteSet) hasFolder(id models.FolderID) bool {
	_, ok := s.folderIDSet[id]
	return ok
}

func (s *deleteSet) len() int {
	return len(s.orderedList)
}

func (j *verifyJob) init() {
	j.toDelete = newDeleteSet()

	switch {
	case j.options.DryRun:
		j.missingFileHandler = j.noopMissingFile
		j.missingFolderHandler = j.noopMissingFolder
	case j.options.PurgeMissing:
		j.missingFileHandler = j.markToDeleteMissingFile
		j.missingFolderHandler = j.markToDeleteMissingFolder
	default:
		j.missingFileHandler = j.markMissingFile
		j.missingFolderHandler = j.markMissingFolder
	}
}

func (j *verifyJob) noopMissingFile(ctx context.Context, f models.File) (processed bool, err error) {
	return true, nil
}

func (j *verifyJob) markMissingFile(ctx context.Context, f models.File) (processed bool, err error) {
	missingSince := time.Now()
	if err := j.Repository.File.SetMissing(ctx, f.Base().ID, &missingSince); err != nil {
		return false, err
	}
	return true, nil
}

func (j *verifyJob) markToDeleteMissingFile(ctx context.Context, f models.File) (processed bool, err error) {
	j.toDelete.add(f.Base().ID, f.Base().Path)
	// needs to be deleted, mark as not processed
	return false, nil
}

func (j *verifyJob) noopMissingFolder(ctx context.Context, f *models.Folder) (processed bool, err error) {
	return true, nil
}

func (j *verifyJob) markMissingFolder(ctx context.Context, f *models.Folder) (processed bool, err error) {
	missingSince := time.Now()
	if err := j.Repository.Folder.SetMissing(ctx, f.ID, &missingSince); err != nil {
		return false, err
	}
	return true, nil
}

func (j *verifyJob) markToDeleteMissingFolder(ctx context.Context, f *models.Folder) (processed bool, err error) {
	j.toDelete.addFolder(f.ID, f.Path)
	// needs to be deleted, mark as not processed
	return false, nil
}

func (j *verifyJob) execute(ctx context.Context) error {
	j.init()
	progress := j.progress

	var (
		fileCount   int
		folderCount int
	)

	r := j.Repository
	if err := r.WithReadTxn(ctx, func(ctx context.Context) error {
		var err error
		fileCount, err = r.File.CountAllInPaths(ctx, j.options.Paths)
		if err != nil {
			return err
		}

		folderCount, err = r.Folder.CountAllInPaths(ctx, j.options.Paths)
		if err != nil {
			return err
		}

		return nil
	}); err != nil {
		return err
	}

	progress.AddTotal(fileCount + folderCount)
	progress.Definite()

	if err := j.assessFolders(ctx); err != nil {
		return err
	}

	if err := j.assessFiles(ctx); err != nil {
		return err
	}

	if j.options.DryRun || !j.options.PurgeMissing {
		// nothing further to do
		return nil
	}

	progress.ExecuteTask(fmt.Sprintf("Purging %d files and folders", j.toDelete.len()), func() {
		entries := make([]purgeEntry, 0, j.toDelete.len())
		for _, ff := range j.toDelete.orderedList {
			if ff.fileID != 0 {
				entries = append(entries, purgeEntry{fileID: ff.fileID, path: j.toDelete.fileIDSet[ff.fileID]})
			}
			if ff.folderID != 0 {
				entries = append(entries, purgeEntry{folderID: ff.folderID, path: j.toDelete.folderIDSet[ff.folderID]})
			}
		}

		j.purger.deleteAll(ctx, entries, func(purgeEntry) {}, progress.Increment)
	})

	return nil
}

// BaseFileFinder is optionally implemented by the file store. It lets the
// files be read without loading everything about them, and in batches that
// don't get slower to read the further through the files they are.
type BaseFileFinder interface {
	// FindBaseFilesInPaths returns up to limit files that are within any of
	// the paths, with IDs greater than afterID, in order of their IDs. Only
	// what is common to all kinds of file needs to be set on them.
	FindBaseFilesInPaths(ctx context.Context, p []string, includeZipContents bool, afterID models.FileID, limit int) ([]*models.BaseFile, error)
}

func (j *verifyJob) assessFiles(ctx context.Context) error {
	r := j.Repository
	includeZipContents := !j.options.IgnoreZipFileContents

	finder, ok := r.File.(BaseFileFinder)
	if !ok {
		return forEachBatch(ctx, r, func(ctx context.Context, offset int) ([]models.File, error) {
			files, err := r.File.FindAllInPaths(ctx, j.options.Paths, includeZipContents, purgeBatchSize, offset)
			if err != nil {
				return nil, fmt.Errorf("error querying for files: %w", err)
			}
			return files, nil
		}, func(files []models.File) (int, error) {
			return purgeBatchSize, j.assessFileBatch(ctx, files)
		})
	}

	var lastID models.FileID
	for {
		if job.IsCancelled(ctx) {
			return nil
		}

		// see forEachBatch
		var found []*models.BaseFile
		if err := r.WithReadTxn(context.WithoutCancel(ctx), func(ctx context.Context) error {
			var err error
			found, err = finder.FindBaseFilesInPaths(ctx, j.options.Paths, includeZipContents, lastID, purgeBatchSize)
			return err
		}); err != nil {
			return fmt.Errorf("error querying for files: %w", err)
		}

		files := make([]models.File, len(found))
		for i, f := range found {
			files[i] = f
		}

		if err := j.assessFileBatch(ctx, files); err != nil {
			return err
		}

		if len(found) != purgeBatchSize {
			return nil
		}

		lastID = found[len(found)-1].ID
	}
}

// assessFileBatch checks whether each of the files is missing, and handles
// those that are.
func (j *verifyJob) assessFileBatch(ctx context.Context, files []models.File) error {
	progress := j.progress

	// get the info for the files that are going to be assessed, and run the
	// path filter for those that exist. A file that is skipped below for
	// another reason has this done for nothing.
	//
	// The filter logs why it excludes a file. Running it here means that,
	// within a batch, those messages aren't in the order of the files.
	infos := j.entryInfos(ctx, len(files), func(i int) entryInfo {
		f := files[i]
		base := f.Base()
		if base.MissingSince != nil || j.toDelete.has(base.ID) {
			return entryInfo{}
		}

		info, err := base.Info(j.FS)
		ret := entryInfo{info: info, err: err}

		// shouldClean uses the result under the same condition
		if info != nil && (err == nil || isNotFound(err)) {
			ret.accepted = j.acceptFile(ctx, f, info)
		}

		return ret
	})
	if infos == nil {
		// cancelled
		return nil
	}

	for i, f := range files {
		path := f.Base().Path
		fileID := f.Base().ID

		// short-cut, don't assess if already missing
		if f.Base().MissingSince != nil {
			// increment progress, no further processing
			progress.Increment()
			continue
		}

		// skip if already added to delete set
		// don't increment progress here, as it will be incremented when the file is processed
		if j.toDelete.has(fileID) {
			continue
		}

		var err error
		progress.ExecuteTask(fmt.Sprintf("Verifying file %s", path), func() {
			if j.shouldClean(f, infos[i]) {
				err = j.handleMissingFile(ctx, f)
			} else {
				// increment progress, no further processing
				progress.Increment()
			}
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// handleMissingFile handles a missing file, along with any files and folders contained in it if it is a zip file.
func (j *verifyJob) handleMissingFile(ctx context.Context, f models.File) error {
	r := j.Repository

	// do all this in a transaction so that all contained files are marked in a single transaction
	if err := r.WithTxn(ctx, func(ctx context.Context) error {
		// add contained files first
		containedFiles, err := r.File.FindByZipFileID(ctx, f.Base().ID)
		if err != nil {
			return fmt.Errorf("error finding contained files for %q: %w", f.Base().Path, err)
		}

		for _, cf := range containedFiles {
			logger.Infof("Marking contained file %q to clean", cf.Base().Path)
			processed, err := j.missingFileHandler(ctx, cf)
			if err != nil {
				return err
			}

			if processed {
				j.progress.Increment()
			}
		}

		// add contained folders as well
		containedFolders, err := r.Folder.FindByZipFileID(ctx, f.Base().ID)
		if err != nil {
			return fmt.Errorf("error finding contained folders for %q: %w", f.Base().Path, err)
		}

		for _, cf := range containedFolders {
			logger.Infof("Marking contained folder %q to clean", cf.Path)
			processed, err := j.missingFolderHandler(ctx, cf)
			if err != nil {
				return err
			}

			if processed {
				j.progress.Increment()
			}
		}

		processed, err := j.missingFileHandler(ctx, f)
		if err != nil {
			return err
		}

		if processed {
			j.progress.Increment()
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

func (j *verifyJob) assessFolders(ctx context.Context) error {
	progress := j.progress
	r := j.Repository
	includeZipContents := !j.options.IgnoreZipFileContents

	return forEachBatch(ctx, r, func(ctx context.Context, offset int) ([]*models.Folder, error) {
		folders, err := r.Folder.FindAllInPaths(ctx, j.options.Paths, includeZipContents, purgeBatchSize, offset)
		if err != nil {
			return nil, fmt.Errorf("error querying for folders: %w", err)
		}
		return folders, nil
	}, func(folders []*models.Folder) (int, error) {
		// see assessFiles
		infos := j.entryInfos(ctx, len(folders), func(i int) entryInfo {
			f := folders[i]
			if f.MissingSince != nil || j.toDelete.hasFolder(f.ID) {
				return entryInfo{}
			}

			info, err := f.Info(j.FS)
			return entryInfo{info: info, err: err}
		})
		if infos == nil {
			// cancelled
			return 0, nil
		}

		for i, f := range folders {
			path := f.Path
			folderID := f.ID

			// don't assess if already missing
			if f.MissingSince != nil {
				// increment progress, no further processing
				progress.Increment()
				continue
			}

			// skip if already added to delete set
			// don't increment progress here, as it will be incremented when the folder is processed
			if j.toDelete.hasFolder(folderID) {
				continue
			}

			var err error
			progress.ExecuteTask(fmt.Sprintf("Verifying folder %s", path), func() {
				if j.shouldCleanFolder(ctx, f, infos[i]) {
					err = j.handleMissingFolder(ctx, f)
				} else {
					// increment progress, no further processing
					progress.Increment()
				}
			})
			if err != nil {
				return 0, err
			}
		}

		return purgeBatchSize, nil
	})
}

func (j *verifyJob) handleMissingFolder(ctx context.Context, folder *models.Folder) error {
	r := j.Repository

	// do all this in a transaction so that all contained files are marked in a single transaction
	if err := r.WithTxn(ctx, func(ctx context.Context) error {
		// add contained files first
		containedFiles, err := r.File.FindByFolderID(ctx, folder.ID)
		if err != nil {
			return fmt.Errorf("error finding contained files for %q: %w", folder.Path, err)
		}

		for _, cf := range containedFiles {
			logger.Infof("Marking contained file %q to clean", cf.Base().Path)
			// progress is not incremented: assessFiles runs afterwards and counts these files
			if _, err := j.missingFileHandler(ctx, cf); err != nil {
				return err
			}
		}

		// it is possible that child folders may be included while parent folders are not
		// so we need to check child folders separately

		// only use the processed return value for the top-level folder
		processed, err := j.missingFolderHandler(ctx, folder)
		if err != nil {
			return err
		}

		if processed {
			j.progress.Increment()
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

func isNotFound(err error) bool {
	// ErrInvalid can occur in zip files where the zip file path changed
	// and the underlying folder did not
	// #3877 - fs.PathError can occur if the network share no longer exists
	var pathErr *fs.PathError
	return err != nil &&
		(errors.Is(err, fs.ErrNotExist) ||
			errors.Is(err, fs.ErrInvalid) ||
			errors.As(err, &pathErr))
}

// shouldClean returns true if the file should be marked as missing. fsInfo is
// the result of getting its info from the filesystem, and of running the
// path filter if it exists.
func (j *verifyJob) shouldClean(f models.File, fsInfo entryInfo) bool {
	path := f.Base().Path

	info, err := fsInfo.info, fsInfo.err
	if err != nil && !isNotFound(err) {
		logger.Errorf("error getting file info for %q, not cleaning: %v", path, err)
		return false
	}

	if info == nil {
		// info is nil - file not exist
		logger.Infof("File not found. Marking as missing: \"%s\"", path)
		return true
	}

	return !fsInfo.accepted
}

// acceptFile runs the path filter for a file that exists. It returns false if
// the file should be cleaned.
func (j *verifyJob) acceptFile(ctx context.Context, f models.File, info fs.FileInfo) bool {
	// need to get the zip file path if present
	zipFilePath := ""
	if f.Base().ZipFile != nil {
		zipFilePath = f.Base().ZipFile.Base().Path
	}

	// don't log anything - assume filter will have logged the reason
	return j.options.PathFilter.Accept(ctx, f.Base().Path, info, zipFilePath)
}

// shouldCleanFolder returns true if the folder should be marked as missing.
// fsInfo is the result of getting its info from the filesystem.
func (j *verifyJob) shouldCleanFolder(ctx context.Context, f *models.Folder, fsInfo entryInfo) bool {
	path := f.Path

	info, err := fsInfo.info, fsInfo.err

	if err != nil && !isNotFound(err) {
		logger.Errorf("error getting folder info for %q, not cleaning: %v", path, err)
		return false
	}

	if info == nil {
		// info is nil - file not exist
		logger.Infof("Folder not found. Marking as missing: \"%s\"", path)
		return true
	}

	// #3261 - handle symlinks
	if info.Mode()&os.ModeSymlink == os.ModeSymlink {
		finalPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			// don't bail out if symlink is invalid
			logger.Infof("Invalid symlink. Marking as missing: \"%s\"", path)
			return true
		}

		info, err = j.FS.Lstat(finalPath)
		if err != nil && !isNotFound(err) {
			logger.Errorf("error getting file info for %q (-> %s), not cleaning: %v", path, finalPath, err)
			return false
		}
	}

	// run through path filter, if returns false then the file should be cleaned
	filter := j.options.PathFilter

	// need to get the zip file path if present
	zipFilePath := ""
	if f.ZipFile != nil {
		zipFilePath = f.ZipFile.Base().Path
	}

	// don't log anything - assume filter will have logged the reason
	return !filter.Accept(ctx, path, info, zipFilePath)
}
