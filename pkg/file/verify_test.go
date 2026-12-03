package file

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/mock"
)

// verifyTestFS reports only the given paths as present.
type verifyTestFS struct {
	scanTestFS
	present map[string]bool
}

func (f verifyTestFS) Lstat(name string) (fs.FileInfo, error) {
	if f.present[name] {
		return scanTestFileInfo{name: name}, nil
	}
	return nil, fs.ErrNotExist
}

type acceptAllPathFilter struct{}

func (acceptAllPathFilter) Accept(ctx context.Context, path string, info fs.FileInfo, zipFilePath string) bool {
	return true
}

type verifyFixture struct {
	db *mocks.Database

	present        *models.BaseFile
	missing        *models.BaseFile
	alreadyMissing *models.BaseFile
	folder         *models.Folder
}

func newVerifyFixture() *verifyFixture {
	since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &verifyFixture{
		db:             mocks.NewDatabase(),
		present:        &models.BaseFile{ID: 1, Path: "/stash/present.mp4"},
		missing:        &models.BaseFile{ID: 2, Path: "/stash/missing.mp4"},
		alreadyMissing: &models.BaseFile{ID: 3, Path: "/stash/gone.mp4", DirEntry: models.DirEntry{MissingSince: &since}},
		folder:         &models.Folder{ID: 1, Path: "/stash"},
	}

	db := f.db
	db.File.On("CountAllInPaths", mock.Anything, mock.Anything).Return(3, nil)
	db.Folder.On("CountAllInPaths", mock.Anything, mock.Anything).Return(1, nil)
	db.Folder.On("FindAllInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).
		Return([]*models.Folder{f.folder}, nil).Once()
	db.File.On("FindAllInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).
		Return([]models.File{f.present, f.missing, f.alreadyMissing}, nil).Once()
	db.File.On("FindByZipFileID", mock.Anything, f.missing.ID).Return([]models.File{}, nil)
	db.Folder.On("FindByZipFileID", mock.Anything, f.missing.ID).Return([]*models.Folder{}, nil)

	return f
}

func (f *verifyFixture) run(t *testing.T, options VerifyOptions) {
	v := &Verifier{
		FS:         verifyTestFS{present: map[string]bool{f.present.Path: true, f.folder.Path: true}},
		Repository: NewRepository(f.db.Repository()),
	}
	options.PathFilter = acceptAllPathFilter{}

	runInJob(t, func(ctx context.Context, progress *job.Progress) {
		v.Verify(ctx, options, progress)
	})
}

func TestVerifyMarksOnlyNewlyMissingFiles(t *testing.T) {
	f := newVerifyFixture()
	f.db.File.On("SetMissing", mock.Anything, f.missing.ID, mock.MatchedBy(func(t *time.Time) bool { return t != nil })).
		Return(nil).Once()

	f.run(t, VerifyOptions{})

	f.db.File.AssertExpectations(t)
	f.db.Folder.AssertNotCalled(t, "SetMissing", mock.Anything, mock.Anything, mock.Anything)
	f.db.File.AssertNotCalled(t, "Destroy", mock.Anything, mock.Anything)
}

func TestVerifyDryRunChangesNothing(t *testing.T) {
	f := newVerifyFixture()

	// purge is ignored in dry run
	f.run(t, VerifyOptions{DryRun: true, PurgeMissing: true})

	f.db.File.AssertNotCalled(t, "SetMissing", mock.Anything, mock.Anything, mock.Anything)
	f.db.File.AssertNotCalled(t, "Destroy", mock.Anything, mock.Anything)
}

func TestVerifyPurgeDeletesNewlyMissingFiles(t *testing.T) {
	f := newVerifyFixture()
	f.db.File.On("Destroy", mock.Anything, f.missing.ID).Return(nil).Once()

	f.run(t, VerifyOptions{PurgeMissing: true})

	f.db.File.AssertExpectations(t)
	f.db.File.AssertNotCalled(t, "SetMissing", mock.Anything, mock.Anything, mock.Anything)
}

// baseFileStore is a file store that can list the files in batches, without
// loading everything about them.
type baseFileStore struct {
	*mocks.FileReaderWriter

	files []*models.BaseFile
	// after holds the ID that each batch was asked for the files after
	after []models.FileID
}

func (s *baseFileStore) FindBaseFilesInPaths(ctx context.Context, p []string, includeZipContents bool, afterID models.FileID, limit int) ([]*models.BaseFile, error) {
	s.after = append(s.after, afterID)

	var ret []*models.BaseFile
	for _, f := range s.files {
		if f.ID > afterID && len(ret) < limit {
			ret = append(ret, f)
		}
	}
	return ret, nil
}

// rejectPathFilter excludes the given paths.
type rejectPathFilter map[string]bool

func (f rejectPathFilter) Accept(ctx context.Context, path string, info fs.FileInfo, zipFilePath string) bool {
	return !f[path]
}

// TestVerifyInBatches verifies more files than fit in a batch, with a file
// store that lists them in batches by ID. The files that are not on the
// filesystem, and those that the filter excludes, are marked as missing.
func TestVerifyInBatches(t *testing.T) {
	const numFiles = purgeBatchSize*2 + 500

	for _, parallelism := range []int{0, 1, 8} {
		since := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		db := mocks.NewDatabase()
		store := &baseFileStore{FileReaderWriter: db.File}

		present := map[string]bool{"/stash": true}
		excluded := rejectPathFilter{}
		wantMissing := map[models.FileID]bool{}

		for i := 1; i <= numFiles; i++ {
			f := &models.BaseFile{ID: models.FileID(i), Path: "/stash/" + string(rune('a'+i%26)) + "/" + time.Duration(i).String()}
			store.files = append(store.files, f)

			switch {
			case i%700 == 0:
				// not on the filesystem
				wantMissing[f.ID] = true
			case i%900 == 0:
				// excluded from the library
				present[f.Path] = true
				excluded[f.Path] = true
				wantMissing[f.ID] = true
			case i%1100 == 0:
				// not on the filesystem, but already known to be missing
				f.MissingSince = &since
			default:
				present[f.Path] = true
			}
		}

		db.File.On("CountAllInPaths", mock.Anything, mock.Anything).Return(numFiles, nil)
		db.Folder.On("CountAllInPaths", mock.Anything, mock.Anything).Return(0, nil)
		db.Folder.On("FindAllInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return([]*models.Folder{}, nil).Once()
		db.File.On("FindByZipFileID", mock.Anything, mock.Anything).Return([]models.File{}, nil)
		db.Folder.On("FindByZipFileID", mock.Anything, mock.Anything).Return([]*models.Folder{}, nil)

		marked := map[models.FileID]bool{}
		db.File.On("SetMissing", mock.Anything, mock.Anything, mock.MatchedBy(func(t *time.Time) bool { return t != nil })).
			Run(func(args mock.Arguments) {
				marked[args.Get(1).(models.FileID)] = true
			}).Return(nil)

		repo := NewRepository(db.Repository())
		repo.File = store

		v := &Verifier{
			FS:          verifyTestFS{present: present},
			Repository:  repo,
			Parallelism: parallelism,
		}

		runInJob(t, func(ctx context.Context, progress *job.Progress) {
			v.Verify(ctx, VerifyOptions{PathFilter: excluded}, progress)
		})

		if len(wantMissing) < 5 {
			t.Fatalf("expected the test to have files to mark as missing")
		}

		if len(marked) != len(wantMissing) {
			t.Errorf("parallelism %d: marked %d files as missing, want %d", parallelism, len(marked), len(wantMissing))
		}
		for id := range wantMissing {
			if !marked[id] {
				t.Errorf("parallelism %d: file %d was not marked as missing", parallelism, id)
			}
		}

		// each batch is asked for after the last file of the one before
		wantAfter := []models.FileID{0, purgeBatchSize, purgeBatchSize * 2}
		if len(store.after) != len(wantAfter) {
			t.Fatalf("parallelism %d: files were listed %d times, want %d", parallelism, len(store.after), len(wantAfter))
		}
		for i, after := range wantAfter {
			if store.after[i] != after {
				t.Errorf("parallelism %d: batch %d listed files after %d, want %d", parallelism, i, store.after[i], after)
			}
		}

		// the files are not loaded in full
		db.File.AssertNotCalled(t, "FindAllInPaths", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	}
}
