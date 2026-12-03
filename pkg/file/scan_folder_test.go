package file

import (
	"context"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// folderTestCalculator is a FingerprintCalculator that reports whether a file
// is missing fingerprints.
type folderTestCalculator struct {
	scanTestFingerprintCalculator
	missing bool
}

func (c folderTestCalculator) IsMissingFingerprints(f *models.BaseFile) bool {
	return c.missing
}

// folderTestDecorator reports whether a file is missing metadata.
type folderTestDecorator struct {
	missing bool
}

func (d folderTestDecorator) Decorate(ctx context.Context, fs models.FS, f models.File) (models.File, error) {
	return f, nil
}

func (d folderTestDecorator) IsMissingMetadata(ctx context.Context, fs models.FS, f models.File) bool {
	return d.missing
}

// acceptAllFilter makes unchanged files run their handlers.
type acceptAllFilter struct{}

func (acceptAllFilter) Accept(ctx context.Context, f models.File) bool { return true }

// folderTestScopedFilter is a filter that answers for a whole folder. The
// filter itself rejects everything, so a file is only accepted if the filter
// for its folder was used.
type folderTestScopedFilter struct {
	rejectAllFilter
	folderAccepts bool
	folders       []models.FolderID
}

func (f *folderTestScopedFilter) ForFolder(ctx context.Context, folder *models.Folder) (Filter, error) {
	f.folders = append(f.folders, folder.ID)
	if f.folderAccepts {
		return acceptAllFilter{}, nil
	}
	return rejectAllFilter{}, nil
}

type folderSnapshotTest struct {
	modTime      time.Time
	fingerprints []models.Fingerprint
	folder       *models.Folder
}

func newFolderSnapshotTest() folderSnapshotTest {
	return folderSnapshotTest{
		modTime:      time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC),
		fingerprints: []models.Fingerprint{{Type: models.FingerprintTypeMD5, Fingerprint: "md5"}},
		folder:       &models.Folder{ID: 10, Path: "/stash/dir"},
	}
}

func (tt folderSnapshotTest) existing() *models.BaseFile {
	return &models.BaseFile{
		ID:             1,
		Path:           "/stash/dir/image.jpg",
		Basename:       "image.jpg",
		ParentFolderID: tt.folder.ID,
		Size:           100,
		DirEntry:       models.DirEntry{ModTime: tt.modTime},
		Fingerprints:   tt.fingerprints,
	}
}

func (tt folderSnapshotTest) scanned() ScannedFile {
	return ScannedFile{
		BaseFile: &models.BaseFile{
			Path:     "/stash/dir/image.jpg",
			Basename: "image.jpg",
			Size:     100,
			DirEntry: models.DirEntry{ModTime: tt.modTime},
		},
		FS:   scanTestFS{caseSensitive: true},
		Info: scanTestFileInfo{name: "image.jpg", size: 100, modTime: tt.modTime},
	}
}

func (tt folderSnapshotTest) scanner(db *mocks.Database) *Scanner {
	return &Scanner{
		FS:                     scanTestFS{caseSensitive: true},
		Repository:             Repository{TxnManager: db, File: db.File, Folder: db.Folder},
		FingerprintCalculator:  folderTestCalculator{scanTestFingerprintCalculator: scanTestFingerprintCalculator{fingerprints: tt.fingerprints}},
		FileDecorators:         []Decorator{folderTestDecorator{}},
		HandlerRequiredFilters: []Filter{rejectAllFilter{}},
	}
}

// TestFolderSnapshotUnchanged checks that a file is only found to be
// unchanged if scanning it individually does nothing.
func TestFolderSnapshotUnchanged(t *testing.T) {
	tt := newFolderSnapshotTest()
	otherTime := tt.modTime.Add(time.Hour)
	zipFileID := models.FileID(5)

	for _, tc := range []struct {
		name string
		// modify the state from that of a file that is unchanged
		scanner  func(s *Scanner)
		existing func(f *models.BaseFile)
		scanned  func(f *ScannedFile)

		// noSnapshot is true if unchanged files can't be recognised at all
		noSnapshot bool
		unchanged  bool
	}{
		{name: "unchanged", unchanged: true},
		{
			name:     "modified",
			existing: func(f *models.BaseFile) { f.ModTime = otherTime },
		},
		{
			name:    "different case",
			scanned: func(f *ScannedFile) { f.Path = "/stash/dir/Image.jpg"; f.Basename = "Image.jpg" },
		},
		{
			name:    "not in folder",
			scanned: func(f *ScannedFile) { f.Path = "/stash/dir/other.jpg"; f.Basename = "other.jpg" },
		},
		{
			name:     "different path",
			existing: func(f *models.BaseFile) { f.Path = "/stash/other/image.jpg" },
		},
		{
			name:     "previously missing",
			existing: func(f *models.BaseFile) { f.MissingSince = &otherTime },
		},
		{
			name:    "missing metadata",
			scanner: func(s *Scanner) { s.FileDecorators = []Decorator{folderTestDecorator{missing: true}} },
		},
		{
			name: "missing fingerprints",
			scanner: func(s *Scanner) {
				c := s.FingerprintCalculator.(folderTestCalculator)
				c.missing = true
				s.FingerprintCalculator = c
			},
		},
		{
			name:    "handler required",
			scanner: func(s *Scanner) { s.HandlerRequiredFilters = []Filter{rejectAllFilter{}, acceptAllFilter{}} },
		},
		{
			name:    "handler required for folder",
			scanner: func(s *Scanner) { s.HandlerRequiredFilters = []Filter{&folderTestScopedFilter{folderAccepts: true}} },
		},
		{
			name:      "handler not required for folder",
			scanner:   func(s *Scanner) { s.HandlerRequiredFilters = []Filter{&folderTestScopedFilter{}} },
			unchanged: true,
		},
		{
			name:    "in zip file",
			scanned: func(f *ScannedFile) { f.ZipFileID = &zipFileID },
		},
		{
			name:       "forced rescan",
			scanner:    func(s *Scanner) { s.Rescan = true },
			noSnapshot: true,
		},
		{
			name:       "handlers always required",
			scanner:    func(s *Scanner) { s.HandlerRequiredFilters = nil },
			noSnapshot: true,
		},
		{
			name: "fingerprints can't be checked",
			scanner: func(s *Scanner) {
				s.FingerprintCalculator = scanTestFingerprintCalculator{fingerprints: tt.fingerprints}
			},
			noSnapshot: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := mocks.NewDatabase()

			scanner := tt.scanner(db)
			if tc.scanner != nil {
				tc.scanner(scanner)
			}

			existing := tt.existing()
			if tc.existing != nil {
				tc.existing(existing)
			}

			scanned := tt.scanned()
			if tc.scanned != nil {
				tc.scanned(&scanned)
			}

			db.File.On("FindByFolderID", mock.Anything, tt.folder.ID).Return([]models.File{existing}, nil).Maybe()

			snapshot, err := scanner.SnapshotFolder(ctx, tt.folder)
			require.NoError(t, err)

			if tc.noSnapshot {
				assert.Nil(t, snapshot)
				return
			}

			require.NotNil(t, snapshot)

			got, unchanged := snapshot.Unchanged(ctx, scanned)
			assert.Equal(t, tc.unchanged, unchanged)

			if !unchanged {
				assert.Nil(t, got)
				return
			}

			assert.Equal(t, existing.ID, got.Base().ID)

			// scanning the file individually must do nothing. The mocks
			// fail the test if anything other than finding the file is
			// called.
			db.File.On("FindByPath", mock.Anything, scanned.Path, true).Return(existing, nil).Once()

			result, err := scanner.ScanFile(ctx, scanned)
			require.NoError(t, err)
			require.NotNil(t, result)

			assert.True(t, result.IsUnchanged())
			assert.False(t, result.HandlerRequired)
			assert.False(t, result.NoLongerMissing)
			assert.False(t, result.FingerprintChanged)
			assert.Equal(t, existing.ID, result.File.Base().ID)
		})
	}
}

func TestFolderSnapshotUsesFolderScopedFilter(t *testing.T) {
	tt := newFolderSnapshotTest()
	ctx := context.Background()
	db := mocks.NewDatabase()

	filter := &folderTestScopedFilter{}

	scanner := tt.scanner(db)
	scanner.HandlerRequiredFilters = []Filter{filter}

	db.File.On("FindByFolderID", mock.Anything, tt.folder.ID).Return([]models.File{tt.existing()}, nil).Once()

	snapshot, err := scanner.SnapshotFolder(ctx, tt.folder)
	require.NoError(t, err)
	require.NotNil(t, snapshot)

	// the filter is asked once for the folder, not for each file
	_, unchanged := snapshot.Unchanged(ctx, tt.scanned())
	assert.True(t, unchanged)
	_, unchanged = snapshot.Unchanged(ctx, tt.scanned())
	assert.True(t, unchanged)

	assert.Equal(t, []models.FolderID{tt.folder.ID}, filter.folders)
	db.File.AssertExpectations(t)
}

// TestScannerUnchangedFolder checks that a folder is found to be unchanged
// exactly when scanning it individually does not update it.
func TestScannerUnchangedFolder(t *testing.T) {
	modTime := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	otherTime := modTime.Add(time.Hour)
	parentID := models.FolderID(1)
	zipFileID := models.FileID(5)

	const path = "/stash/dir"

	for _, tc := range []struct {
		name     string
		existing func(f *models.Folder)
		scanned  func(f *ScannedFile)
		root     bool

		unchanged bool
	}{
		{name: "unchanged", unchanged: true},
		{
			name:     "modified",
			existing: func(f *models.Folder) { f.ModTime = otherTime },
		},
		{
			name:     "previously missing",
			existing: func(f *models.Folder) { f.MissingSince = &otherTime },
		},
		{
			name:     "different path",
			existing: func(f *models.Folder) { f.Path = "/stash/Dir" },
		},
		{
			name:     "no parent",
			existing: func(f *models.Folder) { f.ParentFolderID = nil },
		},
		{
			name:      "root with no parent",
			existing:  func(f *models.Folder) { f.ParentFolderID = nil },
			root:      true,
			unchanged: true,
		},
		{
			name:     "was in zip file",
			existing: func(f *models.Folder) { f.ZipFileID = &zipFileID },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := mocks.NewDatabase()

			scanner := &Scanner{
				FS:         scanTestFS{caseSensitive: true},
				Repository: Repository{TxnManager: db, File: db.File, Folder: db.Folder},
			}
			if tc.root {
				scanner.RootPaths = []string{path}
			}

			existing := &models.Folder{
				ID:             2,
				Path:           path,
				ParentFolderID: &parentID,
				DirEntry:       models.DirEntry{ModTime: modTime},
			}
			if tc.existing != nil {
				tc.existing(existing)
			}

			scanned := ScannedFile{
				BaseFile: &models.BaseFile{
					Path:     path,
					Basename: "dir",
					DirEntry: models.DirEntry{ModTime: modTime},
				},
				FS: scanTestFS{caseSensitive: true},
			}
			if tc.scanned != nil {
				tc.scanned(&scanned)
			}

			existingCopy := *existing
			assert.Equal(t, tc.unchanged, scanner.UnchangedFolder(scanned, &existingCopy))

			// scanning the folder individually updates it only if it was
			// not found to be unchanged
			updated := false
			db.Folder.On("FindByPath", mock.Anything, path, true).Return(existing, nil).Once()
			db.Folder.On("FindByPath", mock.Anything, "/stash", true).Return(&models.Folder{ID: parentID, Path: "/stash"}, nil).Maybe()
			db.Folder.On("Update", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
				updated = true
			}).Return(nil).Maybe()

			_, err := scanner.ScanFolder(ctx, scanned)
			require.NoError(t, err)

			assert.Equal(t, !tc.unchanged, updated)
		})
	}
}
