package autotag

import (
	"context"
	"fmt"
	"slices"

	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// BulkSubjects describes a kind of object that is auto-tagged in bulk.
type BulkSubjects struct {
	// Type is the name of the kind of object, as used in log messages
	Type string
	// TrimFileExt is true if the extension is left out when finding the
	// candidates for a path that is that of a file
	TrimFileExt bool

	Store models.AutoTagBulkReaderWriter
}

// SceneSubjects, ImageSubjects and GallerySubjects return the BulkSubjects
// for the kinds of object that are auto-tagged.
func SceneSubjects(store models.AutoTagBulkReaderWriter) BulkSubjects {
	return BulkSubjects{Type: "scene", Store: store}
}

func ImageSubjects(store models.AutoTagBulkReaderWriter) BulkSubjects {
	return BulkSubjects{Type: "image", Store: store}
}

func GallerySubjects(store models.AutoTagBulkReaderWriter) BulkSubjects {
	// only trim the extension if gallery is file-based
	return BulkSubjects{Type: "gallery", TrimFileExt: true, Store: store}
}

// BulkTagger tags scenes, images and galleries with the performers, studios
// and tags whose names match their paths:
//
//   - each performer and tag that matches is added, if the object doesn't
//     have it
//   - the studio that matches is set, if the object doesn't have a studio
//   - fields that are locked are left as they are
//
// It works on a batch of objects at a time: what it needs to know about them
// is loaded together, and what it adds to them is written in a single
// transaction.
//
// The performers, studios and tags that are matched are those of Matcher.
type BulkTagger struct {
	TxnManager txn.Manager
	Matcher    *match.BulkMatcher

	// Performers, Studios and Tags select what is matched
	Performers bool
	Studios    bool
	Tags       bool
}

// bulkAddition is something that was added to a subject, for logging.
type bulkAddition struct {
	otherType string
	otherName string
}

// bulkUpdate is what is to be added to a subject.
type bulkUpdate struct {
	subject   *models.AutoTagSubject
	update    models.AutoTagUpdate
	additions []bulkAddition
}

// Tag auto-tags the objects with the given IDs. worker must not be used
// concurrently. An error is returned only if the objects could not be
// loaded: failures to update individual objects are logged.
func (t *BulkTagger) Tag(ctx context.Context, worker *match.BulkWorker, subjects BulkSubjects, ids []int) error {
	var loaded []*models.AutoTagSubject

	if err := txn.WithReadTxn(ctx, t.TxnManager, func(ctx context.Context) error {
		var err error
		loaded, err = subjects.Store.FindAutoTagSubjects(ctx, ids, models.AutoTagSubjectOptions{
			PerformerIDs: t.Performers,
			TagIDs:       t.Tags,
		})
		return err
	}); err != nil {
		return fmt.Errorf("loading %ss: %w", subjects.Type, err)
	}

	var updates []bulkUpdate
	for _, s := range loaded {
		if u, found := t.match(worker, subjects, s); found {
			updates = append(updates, u)
		}
	}

	if len(updates) == 0 {
		return nil
	}

	t.apply(ctx, subjects, updates)
	return nil
}

// match returns what is to be added to the subject, if anything.
func (t *BulkTagger) match(worker *match.BulkWorker, subjects BulkSubjects, s *models.AutoTagSubject) (bulkUpdate, bool) {
	ret := bulkUpdate{
		subject: s,
		update:  models.AutoTagUpdate{ID: s.ID},
	}

	if s.Path == "" {
		// nothing to match
		return ret, false
	}

	trimExt := subjects.TrimFileExt && s.FileBased
	// fields that are locked are not modified, and nor is the studio if it is
	// already set
	matchPerformers := t.Performers && !s.PerformersLocked
	matchStudio := t.Studios && !s.HasStudio && !s.StudioLocked
	matchTags := t.Tags && !s.TagsLocked

	if !matchPerformers && !matchStudio && !matchTags {
		return ret, false
	}

	m := worker.Match(s.Path, trimExt, matchStudio)

	if matchPerformers {
		for _, p := range m.Performers {
			if slices.Contains(s.PerformerIDs, p.ID) {
				continue
			}

			ret.update.PerformerIDs = append(ret.update.PerformerIDs, p.ID)
			ret.additions = append(ret.additions, bulkAddition{"performer", p.Name})
		}
	}

	if matchStudio && m.Studio != nil {
		ret.update.StudioID = &m.Studio.ID
		ret.additions = append(ret.additions, bulkAddition{"studio", m.Studio.Name})
	}

	if matchTags {
		for _, tag := range m.Tags {
			if slices.Contains(s.TagIDs, tag.ID) {
				continue
			}

			ret.update.TagIDs = append(ret.update.TagIDs, tag.ID)
			ret.additions = append(ret.additions, bulkAddition{"tag", tag.Name})
		}
	}

	return ret, len(ret.additions) > 0
}

// apply writes the updates, and logs what was added.
func (t *BulkTagger) apply(ctx context.Context, subjects BulkSubjects, updates []bulkUpdate) {
	write := func(updates []bulkUpdate) error {
		toApply := make([]models.AutoTagUpdate, len(updates))
		for i, u := range updates {
			toApply[i] = u.update
		}

		return txn.WithTxn(ctx, t.TxnManager, func(ctx context.Context) error {
			return subjects.Store.ApplyAutoTagUpdates(ctx, toApply)
		})
	}

	logAdded := func(u bulkUpdate) {
		for _, a := range u.additions {
			logger.Infof("Added %s '%s' to %s '%s'", a.otherType, a.otherName, subjects.Type, u.subject.DisplayName)
		}
	}

	err := write(updates)
	if err == nil {
		for _, u := range updates {
			logAdded(u)
		}
		return
	}

	if ctx.Err() != nil {
		return
	}

	// one of the updates couldn't be made, and none of them were. Make them
	// individually, so that only those that fail are left out.
	logger.Debugf("auto-tag: error updating %d %ss, updating individually: %v", len(updates), subjects.Type, err)

	for _, u := range updates {
		if ctx.Err() != nil {
			return
		}

		if err := write([]bulkUpdate{u}); err != nil {
			if ctx.Err() == nil {
				logger.Errorf("auto-tag error: tagging %s %s: %v", subjects.Type, u.subject.DisplayName, err)
			}
			continue
		}

		logAdded(u)
	}
}
