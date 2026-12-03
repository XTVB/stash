package manager

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"sync"

	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
)

// scanWalker walks the library directories for a scan, using several
// goroutines.
//
// It visits the same entries, and treats them the same way, as walking each
// path sequentially with file.SymWalk does. It differs in two ways that matter
// for the time a scan takes:
//
//   - directories are read concurrently. Reading a directory and getting the
//     info of its entries is the bulk of the walk, and it parallelises well.
//   - the entries of a directory are handled together, which lets the scanner
//     load what the database holds for the directory in bulk. Files and
//     folders that have not changed are then recognised without being
//     queried for, or queued, individually. See file.FolderSnapshot.
//
// A folder is always created or updated in the database before anything in
// it is visited, as it is in the sequential walk.
type scanWalker struct {
	j        *ScanJob
	ctx      context.Context
	fs       models.FS
	progress *job.Progress

	mu      sync.Mutex
	cond    *sync.Cond
	pending []scanWalkDir
	// active is the number of directories currently being read
	active int
}

// scanWalkDir is a directory to be read.
type scanWalkDir struct {
	// path is the path of the directory within the library
	path string
	// realPath is the path to read the entries from. It differs from path
	// if the directory was reached through a symlink.
	realPath string
	// scanned is the directory as it is passed to the scanner
	scanned file.ScannedFile
	// folder is the database entry for the directory
	folder *models.Folder
}

// scanWalkEntries holds the accepted entries of a directory.
type scanWalkEntries struct {
	files []file.ScannedFile
	dirs  []scanWalkDir
}

// walk visits everything under the provided paths. It returns once all of
// the files have been queued or skipped, or the context is cancelled.
func (w *scanWalker) walk(paths []string, workers int) {
	if workers < 1 {
		workers = 1
	}

	w.cond = sync.NewCond(&w.mu)

	for _, p := range paths {
		if w.ctx.Err() != nil {
			return
		}

		w.walkRoot(p)
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.worker()
		}()
	}

	wg.Wait()
}

func (w *scanWalker) worker() {
	for {
		dir, ok := w.next()
		if !ok {
			return
		}

		w.walkDirSafe(dir)
		w.done()
	}
}

// next returns the next directory to read. It returns false once there are
// no more directories and none are being read.
func (w *scanWalker) next() (scanWalkDir, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for {
		if w.ctx.Err() != nil {
			// wake the other workers so that they stop as well
			w.cond.Broadcast()
			return scanWalkDir{}, false
		}

		if n := len(w.pending); n > 0 {
			// take the most recently added directory, to walk depth-first.
			// This keeps the number of pending directories small.
			dir := w.pending[n-1]
			w.pending[n-1] = scanWalkDir{}
			w.pending = w.pending[:n-1]
			w.active++
			return dir, true
		}

		if w.active == 0 {
			w.cond.Broadcast()
			return scanWalkDir{}, false
		}

		w.cond.Wait()
	}
}

func (w *scanWalker) done() {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.active--
	if w.active == 0 {
		w.cond.Broadcast()
	}
}

func (w *scanWalker) push(dirs []scanWalkDir) {
	if len(dirs) == 0 {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	// reverse, so that the directories are taken in name order
	for i := len(dirs) - 1; i >= 0; i-- {
		w.pending = append(w.pending, dirs[i])
	}

	w.cond.Broadcast()
}

func (w *scanWalker) walkDirSafe(dir scanWalkDir) {
	defer func() {
		// a panic must not take down the other workers, or leave them
		// waiting for this one
		if p := recover(); p != nil {
			logger.Errorf("panic while walking %s: %v", dir.path, p)
			logger.Errorf(string(debug.Stack()))
		}
	}()

	w.walkDir(dir)
}

// walkRoot visits a top-level path of the scan.
func (w *scanWalker) walkRoot(path string) {
	info, err := w.fs.Lstat(path)
	if err != nil {
		logger.Errorf("error scanning %s: %v", path, err)
		return
	}

	var entries scanWalkEntries
	w.visit(path, path, fs.FileInfoToDirEntry(info), &entries)

	// the database entry of the parent is not known
	w.handleEntries(nil, &entries)
}

// walkDir reads a directory, and handles its entries.
func (w *scanWalker) walkDir(dir scanWalkDir) {
	dirEntries, err := readDirSorted(w.fs, dir.realPath)
	if err != nil {
		// don't let errors prevent scanning. Handle whatever was read.
		logger.Errorf("error scanning %s: %v", dir.path, err)
	}

	var entries scanWalkEntries
	for _, d := range dirEntries {
		if w.ctx.Err() != nil {
			return
		}

		name := d.Name()
		// Prevent infinite loops; this can happen with certain FS implementations (e.g. ZipFS).
		if name == "" || name == "." {
			continue
		}

		w.visit(filepath.Join(dir.path, name), filepath.Join(dir.realPath, name), d, &entries)
	}

	w.handleEntries(dir.folder, &entries)
}

// visit decides what to do with a directory entry. Accepted files and
// directories are added to entries.
func (w *scanWalker) visit(path string, realPath string, d fs.DirEntry, entries *scanWalkEntries) {
	if d.Type()&os.ModeSymlink == os.ModeSymlink {
		finalPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			// don't bail out if symlink is invalid
			logger.Errorf("error scanning %s: %v", path, err)
			return
		}

		info, err := w.fs.Lstat(finalPath)
		if err != nil {
			logger.Errorf("error scanning %s: %v", path, err)
			return
		}

		if info.IsDir() {
			// walk the directory that the link points to, as if it were at
			// the path of the link
			d = fs.FileInfoToDirEntry(info)
			realPath = finalPath
		}
	}

	info, err := d.Info()
	if err != nil {
		logger.Errorf("reading info for %q: %v", path, err)
		return
	}

	ff, err := w.j.acceptEntry(w.ctx, w.fs, path, info, nil)
	if err != nil {
		logger.Errorf("error scanning %s: %v", path, err)
		return
	}

	if ff == nil {
		return
	}

	if info.IsDir() {
		entries.dirs = append(entries.dirs, scanWalkDir{
			path:     path,
			realPath: realPath,
			scanned:  *ff,
		})
		return
	}

	entries.files = append(entries.files, *ff)
}

// handleEntries handles the accepted entries of a directory. parent is the
// database entry for the directory, or nil if it is not known.
func (w *scanWalker) handleEntries(parent *models.Folder, entries *scanWalkEntries) {
	w.handleFolders(parent, entries)
	w.handleFiles(parent, entries.files)
}

// handleFolders ensures that the sub-directories have up to date entries in
// the database, then adds them to be walked.
func (w *scanWalker) handleFolders(parent *models.Folder, entries *scanWalkEntries) {
	if len(entries.dirs) == 0 {
		return
	}

	ctx := w.ctx
	scanner := w.j.scanner

	// load the existing entries for the sub-directories together. Those that
	// are unchanged need nothing done. If this fails, each is handled
	// individually.
	var existing map[string]*models.Folder
	if parent != nil {
		var err error
		existing, err = scanner.SubFolders(ctx, parent)
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Debugf("error loading sub-folders of %q: %v", parent.Path, err)
		}
	}

	toWalk := entries.dirs[:0]
	for _, dir := range entries.dirs {
		if ctx.Err() != nil {
			return
		}

		ff := dir.scanned

		folder := existing[ff.Path]
		if folder == nil || !scanner.UnchangedFolder(ff, folder) {
			var err error
			folder, err = scanner.ScanFolder(ctx, ff)
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					logger.Errorf("error processing %q: %v", dir.path, err)
				}

				// skip the directory since we won't be able to process the files anyway
				continue
			}
		}

		w.progress.Increment()

		dir.folder = folder
		toWalk = append(toWalk, dir)
	}

	w.push(toWalk)
}

// handleFiles queues the files for scanning, apart from those which are known
// to be unchanged.
func (w *scanWalker) handleFiles(parent *models.Folder, files []file.ScannedFile) {
	if len(files) == 0 {
		return
	}

	ctx := w.ctx
	j := w.j

	// load the existing entries for the files together. If this fails, or
	// isn't possible, every file is queued.
	var snapshot *file.FolderSnapshot
	if parent != nil {
		var err error
		snapshot, err = j.scanner.SnapshotFolder(ctx, parent)
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Debugf("error loading files of %q: %v", parent.Path, err)
		}
	}

	for _, ff := range files {
		if ctx.Err() != nil {
			return
		}

		j.count.Add(1)

		if snapshot != nil {
			if existing, unchanged := snapshot.Unchanged(ctx, ff); unchanged {
				j.handleUnchangedFile(ctx, existing)
				j.unchanged.Add(1)
				w.progress.Increment()
				continue
			}
		}

		logger.Tracef("Queueing file %s for scanning", ff.Path)
		j.fileQueue <- ff
	}
}

// readDirSorted reads the named directory, returning its entries sorted by
// name. Entries read before an error are returned along with the error.
func readDirSorted(f models.FS, dirname string) ([]fs.DirEntry, error) {
	dir, err := f.Open(dirname)
	if err != nil {
		return nil, err
	}

	entries, err := dir.ReadDir(-1)
	dir.Close()

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, err
}
