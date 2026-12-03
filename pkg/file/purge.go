package file

import (
	"context"
	"fmt"

	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
)

const purgeBatchSize = 1000

// purgeTxnSize is the number of files or folders that are deleted in a single
// transaction.
const purgeTxnSize = 100

// purger deletes files and folders, along with their associated objects, from the database.
type purger struct {
	Repository    Repository
	PurgeHandlers []PurgeHandler
	TrashPath     string
}

// purgeEntry is a file or a folder to delete.
type purgeEntry struct {
	fileID   models.FileID
	folderID models.FolderID
	path     string
}

func (e purgeEntry) kind() string {
	if e.fileID != 0 {
		return "file"
	}
	return "folder"
}

// destroy deletes the entry, and its associated objects, within a
// transaction.
func (p purger) destroy(ctx context.Context, d *Deleter, e purgeEntry) error {
	if e.fileID != 0 {
		for _, h := range p.PurgeHandlers {
			if err := h.HandleFile(ctx, d, e.fileID); err != nil {
				return err
			}
		}
		return p.Repository.File.Destroy(ctx, e.fileID)
	}

	for _, h := range p.PurgeHandlers {
		if err := h.HandleFolder(ctx, d, e.folderID); err != nil {
			return err
		}
	}
	return p.Repository.Folder.Destroy(ctx, e.folderID)
}

// deleteAll deletes the entries, in order. It returns the number that could
// not be deleted.
//
// The entries are deleted in groups, each in a single transaction, since a
// transaction for each entry costs more than deleting it does. If a group
// can't be deleted, none of it is, and its entries are then deleted one at a
// time, so that only those that fail are left. before is called for each
// entry of a group before the group is deleted, and done for each entry once
// it has been deleted or has failed.
func (p purger) deleteAll(ctx context.Context, entries []purgeEntry, before func(e purgeEntry), done func()) (failed int) {
	for len(entries) > 0 {
		if job.IsCancelled(ctx) {
			return failed
		}

		group := entries[:min(purgeTxnSize, len(entries))]
		entries = entries[len(group):]

		for _, e := range group {
			before(e)
		}

		fileDeleter := NewDeleterWithTrash(p.TrashPath)
		err := p.Repository.WithTxn(ctx, func(ctx context.Context) error {
			fileDeleter.RegisterHooks(ctx)

			if err := p.prepare(ctx, group); err != nil {
				return err
			}

			for _, e := range group {
				if err := p.destroy(ctx, fileDeleter, e); err != nil {
					return fmt.Errorf("deleting %s %q: %w", e.kind(), e.path, err)
				}
			}

			return nil
		})

		if err != nil && len(group) > 1 {
			logger.Debugf("Error deleting %d entries from database, deleting individually: %v", len(group), err)

			for _, e := range group {
				if !p.deleteEntry(ctx, e) {
					failed++
				}
				done()
			}

			continue
		}

		if err != nil {
			logger.Errorf("Error deleting %s %q from database: %s", group[0].kind(), group[0].path, err.Error())
			failed++
		}

		for range group {
			done()
		}
	}

	return failed
}

// prepare lets the handlers that support it load what they need for the
// files in a group of entries.
func (p purger) prepare(ctx context.Context, group []purgeEntry) error {
	var fileIDs []models.FileID
	for _, e := range group {
		if e.fileID != 0 {
			fileIDs = append(fileIDs, e.fileID)
		}
	}

	if len(fileIDs) == 0 {
		return nil
	}

	for _, h := range p.PurgeHandlers {
		if preparer, ok := h.(PurgePreparer); ok {
			if err := preparer.PrepareFiles(ctx, fileIDs); err != nil {
				return fmt.Errorf("preparing to delete files: %w", err)
			}
		}
	}

	return nil
}

// deleteEntry deletes the entry in a transaction of its own. It returns false
// if it could not be deleted.
func (p purger) deleteEntry(ctx context.Context, e purgeEntry) bool {
	return p.delete(ctx, e.kind(), e.path, func(ctx context.Context, d *Deleter) error {
		if err := p.prepare(ctx, []purgeEntry{e}); err != nil {
			return err
		}
		return p.destroy(ctx, d, e)
	})
}

func (p purger) delete(ctx context.Context, kind, fn string, destroy func(ctx context.Context, d *Deleter) error) bool {
	fileDeleter := NewDeleterWithTrash(p.TrashPath)
	if err := p.Repository.WithTxn(ctx, func(ctx context.Context) error {
		fileDeleter.RegisterHooks(ctx)
		return destroy(ctx, fileDeleter)
	}); err != nil {
		logger.Errorf("Error deleting %s %q from database: %s", kind, fn, err.Error())
		return false
	}

	return true
}

// forEachBatch fetches items in batches of purgeBatchSize until a short batch is returned or the job is cancelled.
// visit returns how far to advance the offset for the next fetch.
func forEachBatch[T any](ctx context.Context, r Repository, fetch func(ctx context.Context, offset int) ([]T, error), visit func(batch []T) (advance int, err error)) error {
	offset := 0
	for {
		if job.IsCancelled(ctx) {
			return nil
		}

		// a batch is a bounded read, and cancellation is checked between
		// batches. A cancellable context makes the database driver start a
		// goroutine for every row that it reads.
		var batch []T
		if err := r.WithReadTxn(context.WithoutCancel(ctx), func(ctx context.Context) error {
			var err error
			batch, err = fetch(ctx, offset)
			return err
		}); err != nil {
			return err
		}

		advance, err := visit(batch)
		if err != nil {
			return err
		}

		if len(batch) != purgeBatchSize {
			return nil
		}
		offset += advance
	}
}
