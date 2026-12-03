package manager

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/fsutil"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// walkTestFilter accepts media files, and all directories other than those
// named skipped.
type walkTestFilter struct{}

func (walkTestFilter) Accept(ctx context.Context, path string, info fs.FileInfo, zipFilePath string) bool {
	if info.IsDir() {
		return filepath.Base(path) != "skipped"
	}

	ext := filepath.Ext(path)
	return ext == ".mp4" || ext == ".jpg"
}

// walkTestResult records what a walk did.
type walkTestResult struct {
	// files holds a description of each file that was queued
	files []string
	// folders holds the path of each folder that was scanned
	folders []string
}

// walkTestJob returns a scan job that uses a mock database in which every
// folder exists, and has no files. The folders that are scanned are recorded
// in result.
func walkTestJob(result *walkTestResult) *ScanJob {
	db := mocks.NewDatabase()

	var mu sync.Mutex
	ids := make(map[string]models.FolderID)

	// returns a folder that needs to be updated, so that every folder is
	// handled by the scanner, rather than being found to be unchanged
	folder := func(path string) *models.Folder {
		mu.Lock()
		defer mu.Unlock()

		id, found := ids[path]
		if !found {
			id = models.FolderID(len(ids) + 1)
			ids[path] = id
		}

		parentID := models.FolderID(1000000)
		return &models.Folder{ID: id, Path: path, ParentFolderID: &parentID}
	}

	db.Folder.On("FindByPath", mock.Anything, mock.Anything, true).Return(func(ctx context.Context, path string, caseSensitive bool) *models.Folder {
		mu.Lock()
		result.folders = append(result.folders, path)
		mu.Unlock()

		return folder(path)
	}, nil)
	db.Folder.On("Update", mock.Anything, mock.Anything).Return(nil)
	db.Folder.On("FindByParentFolderID", mock.Anything, mock.Anything).Return(nil, nil)

	return &ScanJob{
		scanner: &file.Scanner{
			FS:          &file.OsFS{},
			Repository:  file.Repository{TxnManager: db, File: db.File, Folder: db.Folder},
			ScanFilters: []file.PathFilter{walkTestFilter{}},
		},
		fileQueue: make(chan file.ScannedFile, 1000),
	}
}

func (r *walkTestResult) collect(j *ScanJob) {
	for f := range j.fileQueue {
		link := ""
		if f.Info.Mode()&os.ModeSymlink != 0 {
			link = " (link)"
		}
		r.files = append(r.files, f.Path+link+" size="+strings.Repeat("x", int(f.Size)))
	}

	sort.Strings(r.files)
	sort.Strings(r.folders)
}

// TestScanWalker checks which files are queued, and which folders are
// scanned, when walking a directory tree.
func TestScanWalker(t *testing.T) {
	root := t.TempDir()

	// resolve symlinks in the temporary directory itself, so that the paths
	// of linked files are as expected
	root, err := filepath.EvalSymlinks(root)
	require.NoError(t, err)

	lib := filepath.Join(root, "lib")
	lib2 := filepath.Join(root, "lib2")
	outside := filepath.Join(root, "outside")

	// a directory name that is stored in its composed form
	const decomposed = "cafe\u0301"
	composed := fsutil.NormalizePath(decomposed)

	for path, size := range map[string]int{
		filepath.Join(lib, "a.mp4"):                          1,
		filepath.Join(lib, "notes.txt"):                      2,
		filepath.Join(lib, "sub", "b.jpg"):                   3,
		filepath.Join(lib, "sub", "c.mp4"):                   4,
		filepath.Join(lib, "sub", "deep", "deeper", "d.mp4"): 5,
		filepath.Join(lib, "sub", "skipped", "e.mp4"):        6,
		filepath.Join(lib, "skipped", "f.mp4"):               7,
		filepath.Join(lib, decomposed, "g.mp4"):              8,
		filepath.Join(lib, "zz", "h.jpg"):                    9,
		filepath.Join(lib2, "i.mp4"):                         10,
		filepath.Join(outside, "j.mp4"):                      11,
		filepath.Join(outside, "nested", "k.jpg"):            12,
		filepath.Join(outside, "nested", "skipped", "l.jpg"): 13,
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", size)), 0644))
	}

	require.NoError(t, os.MkdirAll(filepath.Join(lib, "empty"), 0755))

	// a link to a directory, a link to a file, and a broken link
	if err := os.Symlink(outside, filepath.Join(lib, "linked")); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	require.NoError(t, os.Symlink(filepath.Join(outside, "j.mp4"), filepath.Join(lib, "sub", "link.mp4")))
	require.NoError(t, os.Symlink(filepath.Join(root, "missing.mp4"), filepath.Join(lib, "broken.mp4")))

	// two directories, a file, and a path that doesn't exist
	paths := []string{lib, lib2, filepath.Join(outside, "j.mp4"), filepath.Join(root, "missing")}

	queued := func(size int, link bool, elem ...string) string {
		ret := filepath.Join(elem...)
		if link {
			ret += " (link)"
		}
		return ret + " size=" + strings.Repeat("x", size)
	}

	// the media files, other than those in directories that are skipped.
	// Those reached through a linked directory are at the path of the link,
	// and a linked file has the size of the file that it links to.
	wantFiles := []string{
		queued(1, false, lib, "a.mp4"),
		queued(8, false, lib, composed, "g.mp4"),
		queued(11, false, lib, "linked", "j.mp4"),
		queued(12, false, lib, "linked", "nested", "k.jpg"),
		queued(3, false, lib, "sub", "b.jpg"),
		queued(4, false, lib, "sub", "c.mp4"),
		queued(5, false, lib, "sub", "deep", "deeper", "d.mp4"),
		queued(11, true, lib, "sub", "link.mp4"),
		queued(9, false, lib, "zz", "h.jpg"),
		queued(10, false, lib2, "i.mp4"),
		queued(11, false, outside, "j.mp4"),
	}
	sort.Strings(wantFiles)

	// every directory that isn't skipped, including the empty one
	wantFolders := []string{
		lib,
		filepath.Join(lib, composed),
		filepath.Join(lib, "empty"),
		filepath.Join(lib, "linked"),
		filepath.Join(lib, "linked", "nested"),
		filepath.Join(lib, "sub"),
		filepath.Join(lib, "sub", "deep"),
		filepath.Join(lib, "sub", "deep", "deeper"),
		filepath.Join(lib, "zz"),
		lib2,
	}
	sort.Strings(wantFolders)

	ctx := context.Background()

	for _, workers := range []int{1, 2, 8} {
		var got walkTestResult
		j := walkTestJob(&got)

		w := &scanWalker{
			j:        j,
			ctx:      ctx,
			fs:       &file.OsFS{},
			progress: &job.Progress{},
		}
		w.walk(paths, workers)
		close(j.fileQueue)

		got.collect(j)

		assert.Equal(t, wantFiles, got.files, "files queued with %d workers", workers)
		assert.Equal(t, wantFolders, got.folders, "folders scanned with %d workers", workers)
		assert.Equal(t, int64(len(wantFiles)), j.count.Load())
	}
}

func TestScanWalkerStopsWhenCancelled(t *testing.T) {
	root := t.TempDir()

	for _, dir := range []string{"a", "b", "c"} {
		path := filepath.Join(root, dir, "x.mp4")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
		require.NoError(t, os.WriteFile(path, []byte("x"), 0644))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var got walkTestResult
	j := walkTestJob(&got)

	w := &scanWalker{
		j:        j,
		ctx:      ctx,
		fs:       &file.OsFS{},
		progress: &job.Progress{},
	}

	// must return, without queuing anything
	w.walk([]string{root}, 4)
	close(j.fileQueue)

	got.collect(j)
	assert.Empty(t, got.files)
}
