package file

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/mock"
)

type failingPurgeHandler struct{}

func (failingPurgeHandler) HandleFile(ctx context.Context, fileDeleter *Deleter, fileID models.FileID) error {
	return errors.New("delete failed")
}

func (failingPurgeHandler) HandleFolder(ctx context.Context, fileDeleter *Deleter, folderID models.FolderID) error {
	return errors.New("delete failed")
}

// runInJob runs fn with a real job progress, failing the test if it does not finish.
func runInJob(t *testing.T, fn func(ctx context.Context, progress *job.Progress)) {
	t.Helper()

	done := make(chan struct{})
	m := job.NewManager()
	defer m.Stop()
	m.Add(context.Background(), "test", job.MakeJobExec(func(ctx context.Context, progress *job.Progress) error {
		defer close(done)
		fn(ctx, progress)
		return nil
	}))

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("job did not finish")
	}
}

func makeMissingFiles(n int) []models.File {
	files := make([]models.File, n)
	for i := range files {
		files[i] = &models.BaseFile{ID: models.FileID(i + 1), Path: "missing.mp4"}
	}
	return files
}

func expectMissingCounts(db *mocks.Database, files, folders int) {
	db.File.On("CountMissingInPaths", mock.Anything, mock.Anything, mock.Anything).Return(files, nil)
	db.Folder.On("CountMissingInPaths", mock.Anything, mock.Anything, mock.Anything).Return(folders, nil)
}

// A full batch of files that fail to delete must not be refetched forever.
func TestPurgeMissingSkipsFailedDeletes(t *testing.T) {
	files := makeMissingFiles(purgeBatchSize)

	db := mocks.NewDatabase()
	expectMissingCounts(db, purgeBatchSize, 0)
	db.File.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return(files, nil).Once()
	db.File.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, purgeBatchSize).Return([]models.File{}, nil).Once()
	db.Folder.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return([]*models.Folder{}, nil).Once()

	p := &MissingPurger{
		Repository:    NewRepository(db.Repository()),
		PurgeHandlers: []PurgeHandler{failingPurgeHandler{}},
	}
	runInJob(t, func(ctx context.Context, progress *job.Progress) {
		p.PurgeMissing(ctx, PurgeMissingOptions{}, progress)
	})

	db.File.AssertExpectations(t)
	db.Folder.AssertExpectations(t)
}

func TestPurgeMissingDeletesMarkedFilesAndFolders(t *testing.T) {
	file := &models.BaseFile{ID: 1, Path: "/stash/missing.mp4"}
	folder := &models.Folder{ID: 2, Path: "/stash/missing"}
	cutoff := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	paths := []string{"/stash"}

	db := mocks.NewDatabase()
	expectMissingCounts(db, 1, 1)
	db.File.On("FindMissingInPaths", mock.Anything, paths, &cutoff, purgeBatchSize, 0).Return([]models.File{file}, nil).Once()
	db.Folder.On("FindMissingInPaths", mock.Anything, paths, &cutoff, purgeBatchSize, 0).Return([]*models.Folder{folder}, nil).Once()
	db.File.On("Destroy", mock.Anything, file.ID).Return(nil).Once()
	db.Folder.On("Destroy", mock.Anything, folder.ID).Return(nil).Once()

	p := &MissingPurger{Repository: NewRepository(db.Repository())}
	runInJob(t, func(ctx context.Context, progress *job.Progress) {
		p.PurgeMissing(ctx, PurgeMissingOptions{Paths: paths, MissingSinceBefore: &cutoff}, progress)
	})

	db.File.AssertExpectations(t)
	db.Folder.AssertExpectations(t)
}

// Dry run deletes nothing and pages through full batches.
func TestPurgeMissingDryRunDeletesNothing(t *testing.T) {
	db := mocks.NewDatabase()
	expectMissingCounts(db, purgeBatchSize+1, 0)
	db.File.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return(makeMissingFiles(purgeBatchSize), nil).Once()
	db.File.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, purgeBatchSize).Return(makeMissingFiles(1), nil).Once()
	db.Folder.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return([]*models.Folder{}, nil).Once()

	p := &MissingPurger{Repository: NewRepository(db.Repository())}
	runInJob(t, func(ctx context.Context, progress *job.Progress) {
		p.PurgeMissing(ctx, PurgeMissingOptions{DryRun: true}, progress)
	})

	db.File.AssertExpectations(t)
	db.Folder.AssertExpectations(t)
	db.File.AssertNotCalled(t, "Destroy", mock.Anything, mock.Anything)
}

// countingTxnManager counts the write transactions that are begun.
type countingTxnManager struct {
	*mocks.Database
	writes int
}

func (m *countingTxnManager) Begin(ctx context.Context, writable bool) (context.Context, error) {
	if writable {
		m.writes++
	}
	return m.Database.Begin(ctx, writable)
}

// recordingPurgeHandler records what it is asked to do, and fails for one
// file.
type recordingPurgeHandler struct {
	failOn models.FileID

	prepared [][]models.FileID
	handled  []models.FileID
}

func (h *recordingPurgeHandler) PrepareFiles(ctx context.Context, fileIDs []models.FileID) error {
	h.prepared = append(h.prepared, append([]models.FileID{}, fileIDs...))
	return nil
}

func (h *recordingPurgeHandler) HandleFile(ctx context.Context, fileDeleter *Deleter, fileID models.FileID) error {
	// a file is only handled once it has been prepared for
	last := h.prepared[len(h.prepared)-1]
	found := false
	for _, id := range last {
		found = found || id == fileID
	}
	if !found {
		return errors.New("file was not prepared")
	}

	if fileID == h.failOn {
		return errors.New("delete failed")
	}

	h.handled = append(h.handled, fileID)
	return nil
}

func (h *recordingPurgeHandler) HandleFolder(ctx context.Context, fileDeleter *Deleter, folderID models.FolderID) error {
	return nil
}

func purgeMissingFilesTest(t *testing.T, numFiles int, handler *recordingPurgeHandler) (destroyed []models.FileID, writes int) {
	t.Helper()

	db := mocks.NewDatabase()
	expectMissingCounts(db, numFiles, 0)

	files := makeMissingFiles(numFiles)
	db.File.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return(files, nil).Once()
	db.Folder.On("FindMissingInPaths", mock.Anything, mock.Anything, mock.Anything, purgeBatchSize, 0).Return([]*models.Folder{}, nil).Once()

	db.File.On("Destroy", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		destroyed = append(destroyed, args.Get(1).(models.FileID))
	}).Return(nil)

	txnManager := &countingTxnManager{Database: db}
	repo := NewRepository(db.Repository())
	repo.TxnManager = txnManager

	p := &MissingPurger{
		Repository:    repo,
		PurgeHandlers: []PurgeHandler{handler},
	}
	runInJob(t, func(ctx context.Context, progress *job.Progress) {
		p.PurgeMissing(ctx, PurgeMissingOptions{}, progress)
	})

	return destroyed, txnManager.writes
}

// Files are deleted in order, a group at a time.
func TestPurgeMissingDeletesInGroups(t *testing.T) {
	const numFiles = purgeTxnSize*2 + 50

	handler := &recordingPurgeHandler{}
	destroyed, writes := purgeMissingFilesTest(t, numFiles, handler)

	if len(destroyed) != numFiles {
		t.Fatalf("destroyed %d files, want %d", len(destroyed), numFiles)
	}
	for i, id := range destroyed {
		if id != models.FileID(i+1) {
			t.Fatalf("file %d was destroyed at position %d", id, i)
		}
	}

	// two full groups, and the rest
	if writes != 3 {
		t.Errorf("used %d transactions, want 3", writes)
	}

	// the handler is told about each group before handling its files
	if len(handler.prepared) != 3 || len(handler.prepared[0]) != purgeTxnSize || len(handler.prepared[2]) != 50 {
		t.Errorf("unexpected groups prepared: %d", len(handler.prepared))
	}
	if len(handler.handled) != numFiles {
		t.Errorf("handled %d files, want %d", len(handler.handled), numFiles)
	}
}

// A file that can't be deleted doesn't stop the others in its group from
// being deleted.
func TestPurgeMissingFailedDeleteInGroup(t *testing.T) {
	const numFiles = purgeTxnSize + 10
	const failOn = models.FileID(42)

	handler := &recordingPurgeHandler{failOn: failOn}
	destroyed, _ := purgeMissingFilesTest(t, numFiles, handler)

	// the files before the one that failed are destroyed again when its
	// group is retried: the mock doesn't roll back
	last := map[models.FileID]bool{}
	for _, id := range destroyed {
		last[id] = true
	}

	if last[failOn] {
		t.Errorf("file %d should not have been destroyed", failOn)
	}
	for i := 1; i <= numFiles; i++ {
		if id := models.FileID(i); id != failOn && !last[id] {
			t.Errorf("file %d was not destroyed", id)
		}
	}
}
