package autotag

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testName = "Foo's Bar"

// fakeBulkStore is an in-memory models.AutoTagBulkReaderWriter.
type fakeBulkStore struct {
	subjects map[int]*models.AutoTagSubject

	// applied holds the updates that were made, in order
	applied []models.AutoTagUpdate
	// calls is the number of times that updates were applied
	calls int

	// failOn makes applying an update to the object with this ID fail
	failOn int
}

func newFakeBulkStore(subjects ...*models.AutoTagSubject) *fakeBulkStore {
	ret := &fakeBulkStore{subjects: make(map[int]*models.AutoTagSubject)}
	for i, s := range subjects {
		s.ID = i + 1
		if s.DisplayName == "" {
			s.DisplayName = s.Path
		}
		ret.subjects[s.ID] = s
	}
	return ret
}

func (s *fakeBulkStore) ids() []int {
	ret := make([]int, 0, len(s.subjects))
	for id := range s.subjects {
		ret = append(ret, id)
	}
	slices.Sort(ret)
	return ret
}

func (s *fakeBulkStore) FindAutoTagSubjects(ctx context.Context, ids []int, options models.AutoTagSubjectOptions) ([]*models.AutoTagSubject, error) {
	var ret []*models.AutoTagSubject
	for _, id := range ids {
		subject, found := s.subjects[id]
		if !found {
			continue
		}

		// only what was asked for is loaded
		c := *subject
		if !options.PerformerIDs {
			c.PerformerIDs = nil
		}
		if !options.TagIDs {
			c.TagIDs = nil
		}
		ret = append(ret, &c)
	}
	return ret, nil
}

func (s *fakeBulkStore) ApplyAutoTagUpdates(ctx context.Context, updates []models.AutoTagUpdate) error {
	s.calls++

	// as a transaction does, apply all of the updates or none of them
	for _, u := range updates {
		if u.ID == s.failOn {
			return errors.New("update failed")
		}
	}

	s.applied = append(s.applied, updates...)
	return nil
}

// update returns the update that was applied to the object with the ID, and
// whether there was one.
func (s *fakeBulkStore) update(id int) (models.AutoTagUpdate, bool) {
	for _, u := range s.applied {
		if u.ID == id {
			return u, true
		}
	}
	return models.AutoTagUpdate{}, false
}

var (
	testPerformer = &models.Performer{ID: 11, Name: testName}
	testStudio    = &models.Studio{ID: 22, Name: testName}
	testTag       = &models.Tag{ID: 33, Name: testName}
)

func testEntities() match.BulkEntities {
	return match.BulkEntities{
		Performers: []*models.Performer{testPerformer, {ID: 12, Name: "Other Performer"}},
		Studios:    []match.BulkStudio{{Studio: testStudio}, {Studio: &models.Studio{ID: 23, Name: "Other Studio"}, Aliases: []string{"Alias Studio"}}},
		Tags:       []match.BulkTag{{Tag: testTag}, {Tag: &models.Tag{ID: 34, Name: "Other Tag"}, Aliases: []string{"Alias Tag"}}},
	}
}

func newTestTagger(entities match.BulkEntities) *BulkTagger {
	return &BulkTagger{
		TxnManager: mocks.NewDatabase(),
		Matcher:    match.NewBulkMatcher(entities),
		Performers: true,
		Studios:    true,
		Tags:       true,
	}
}

func tagAll(t *testing.T, tagger *BulkTagger, subjects BulkSubjects) {
	t.Helper()

	store := subjects.Store.(*fakeBulkStore)
	require.NoError(t, tagger.Tag(testCtx, tagger.Matcher.NewWorker(), subjects, store.ids()))
}

// TestBulkTaggerPaths checks that objects are tagged where the name is found
// in their path, and only there, for each kind of object and each way of
// finding candidates.
func TestBulkTaggerPaths(t *testing.T) {
	for _, kind := range []struct {
		name     string
		ext      string
		subjects func(store models.AutoTagBulkReaderWriter) BulkSubjects
	}{
		{"scene", sceneExt, SceneSubjects},
		{"image", imageExt, ImageSubjects},
		{"gallery", galleryExt, GallerySubjects},
	} {
		for _, byPrefix := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s byPrefix=%v", kind.name, byPrefix), func(t *testing.T) {
				matching, notMatching := generateTestPaths(testName, kind.ext)

				var all []*models.AutoTagSubject
				for _, path := range append(slices.Clone(matching), notMatching...) {
					all = append(all, &models.AutoTagSubject{Path: path, FileBased: true})
				}
				store := newFakeBulkStore(all...)

				entities := testEntities()
				entities.CandidatesByPrefix = byPrefix

				tagAll(t, newTestTagger(entities), kind.subjects(store))

				for _, subject := range store.subjects {
					update, updated := store.update(subject.ID)

					if !slices.Contains(matching, subject.Path) {
						assert.False(t, updated, "path %q was tagged with %+v", subject.Path, update)
						continue
					}

					if !assert.True(t, updated, "path %q was not tagged", subject.Path) {
						continue
					}

					assert.Equal(t, []int{testPerformer.ID}, update.PerformerIDs, "performers for path %q", subject.Path)
					assert.Equal(t, []int{testTag.ID}, update.TagIDs, "tags for path %q", subject.Path)
					if assert.NotNil(t, update.StudioID, "studio for path %q", subject.Path) {
						assert.Equal(t, testStudio.ID, *update.StudioID, "studio for path %q", subject.Path)
					}
				}
			})
		}
	}
}

func TestBulkTaggerExisting(t *testing.T) {
	path := filepath.Join("dir", testName+".mp4")
	otherPath := filepath.Join("dir", "other performer other tag alias studio.mp4")

	for _, tc := range []struct {
		name    string
		subject models.AutoTagSubject

		// what is expected to be added. No update is expected if there is
		// nothing to add.
		performers []int
		tags       []int
		studio     int
	}{
		{
			name:       "nothing existing",
			subject:    models.AutoTagSubject{Path: path},
			performers: []int{11}, tags: []int{33}, studio: 22,
		},
		{
			name:    "has performer",
			subject: models.AutoTagSubject{Path: path, PerformerIDs: []int{11, 99}},
			tags:    []int{33}, studio: 22,
		},
		{
			name:       "has tag",
			subject:    models.AutoTagSubject{Path: path, TagIDs: []int{33}},
			performers: []int{11}, studio: 22,
		},
		{
			name:       "has other performer and tag",
			subject:    models.AutoTagSubject{Path: path, PerformerIDs: []int{12}, TagIDs: []int{34}},
			performers: []int{11}, tags: []int{33}, studio: 22,
		},
		{
			// the studio is not changed
			name:       "has studio",
			subject:    models.AutoTagSubject{Path: path, HasStudio: true},
			performers: []int{11}, tags: []int{33},
		},
		{
			name:    "has everything",
			subject: models.AutoTagSubject{Path: path, PerformerIDs: []int{11}, TagIDs: []int{33}, HasStudio: true},
		},
		{
			name:    "performers locked",
			subject: models.AutoTagSubject{Path: path, PerformersLocked: true},
			tags:    []int{33}, studio: 22,
		},
		{
			name:       "studio locked",
			subject:    models.AutoTagSubject{Path: path, StudioLocked: true},
			performers: []int{11}, tags: []int{33},
		},
		{
			name:       "tags locked",
			subject:    models.AutoTagSubject{Path: path, TagsLocked: true},
			performers: []int{11}, studio: 22,
		},
		{
			name:    "everything locked",
			subject: models.AutoTagSubject{Path: path, PerformersLocked: true, StudioLocked: true, TagsLocked: true},
		},
		{
			name:       "aliases",
			subject:    models.AutoTagSubject{Path: otherPath},
			performers: []int{12}, tags: []int{34}, studio: 23,
		},
		{
			name:    "no path",
			subject: models.AutoTagSubject{Path: "", DisplayName: testName},
		},
		{
			name:    "nothing found",
			subject: models.AutoTagSubject{Path: filepath.Join("dir", "nothing.mp4")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := tc.subject
			store := newFakeBulkStore(&subject)

			tagAll(t, newTestTagger(testEntities()), SceneSubjects(store))

			update, updated := store.update(subject.ID)

			if len(tc.performers) == 0 && len(tc.tags) == 0 && tc.studio == 0 {
				assert.False(t, updated, "unexpected update %+v", update)
				assert.Zero(t, store.calls, "nothing should be written")
				return
			}

			require.True(t, updated)
			assert.Equal(t, tc.performers, update.PerformerIDs)
			assert.Equal(t, tc.tags, update.TagIDs)

			if tc.studio == 0 {
				assert.Nil(t, update.StudioID)
			} else if assert.NotNil(t, update.StudioID) {
				assert.Equal(t, tc.studio, *update.StudioID)
			}
		})
	}
}

// TestBulkTaggerSelection checks that only what the tagger is set to match is
// added.
func TestBulkTaggerSelection(t *testing.T) {
	path := filepath.Join("dir", testName+".mp4")

	for _, tc := range []struct {
		performers, studios, tags bool
	}{
		{true, false, false},
		{false, true, false},
		{false, false, true},
		{true, true, false},
		{false, false, false},
	} {
		t.Run(fmt.Sprintf("performers=%v studios=%v tags=%v", tc.performers, tc.studios, tc.tags), func(t *testing.T) {
			store := newFakeBulkStore(&models.AutoTagSubject{Path: path})

			tagger := newTestTagger(testEntities())
			tagger.Performers = tc.performers
			tagger.Studios = tc.studios
			tagger.Tags = tc.tags

			tagAll(t, tagger, SceneSubjects(store))

			update, updated := store.update(1)
			assert.Equal(t, tc.performers || tc.studios || tc.tags, updated)

			assert.Equal(t, tc.performers, len(update.PerformerIDs) > 0)
			assert.Equal(t, tc.studios, update.StudioID != nil)
			assert.Equal(t, tc.tags, len(update.TagIDs) > 0)
		})
	}
}

// TestBulkTaggerStudio checks which studio is set where more than one is
// found.
func TestBulkTaggerStudio(t *testing.T) {
	entities := match.BulkEntities{
		Studios: []match.BulkStudio{
			{Studio: &models.Studio{ID: 1, Name: "First"}},
			{Studio: &models.Studio{ID: 2, Name: "Second"}, Aliases: []string{"Two"}},
		},
	}

	for path, want := range map[string]int{
		filepath.Join("first", "second", "x.mp4"): 2,
		filepath.Join("second", "first", "x.mp4"): 1,
		filepath.Join("second", "first two.mp4"):  2,
		filepath.Join("two", "x first.mp4"):       1,
	} {
		store := newFakeBulkStore(&models.AutoTagSubject{Path: path})
		tagAll(t, newTestTagger(entities), SceneSubjects(store))

		update, updated := store.update(1)
		if assert.True(t, updated, path) && assert.NotNil(t, update.StudioID, path) {
			assert.Equal(t, want, *update.StudioID, path)
		}
	}
}

// TestBulkTaggerGalleryExtension checks that the extension of a gallery that
// is a file isn't used to find its candidates, but is for one that is a
// folder.
func TestBulkTaggerGalleryExtension(t *testing.T) {
	entities := match.BulkEntities{
		Tags:               []match.BulkTag{{Tag: &models.Tag{ID: 1, Name: "zip"}}},
		CandidatesByPrefix: true,
	}

	path := filepath.Join("dir", "gallery.zip")

	store := newFakeBulkStore(
		&models.AutoTagSubject{Path: path, FileBased: true},
		&models.AutoTagSubject{Path: path, FileBased: false},
	)

	tagAll(t, newTestTagger(entities), GallerySubjects(store))

	_, updated := store.update(1)
	assert.False(t, updated, "file-based gallery")
	_, updated = store.update(2)
	assert.True(t, updated, "folder-based gallery")

	// the extension of other kinds of object is used
	store = newFakeBulkStore(&models.AutoTagSubject{Path: path, FileBased: true})
	tagAll(t, newTestTagger(entities), SceneSubjects(store))

	_, updated = store.update(1)
	assert.True(t, updated, "scene")
}

// TestBulkTaggerFailedUpdate checks that when an update can't be made, the
// other updates in the batch still are.
func TestBulkTaggerFailedUpdate(t *testing.T) {
	path := filepath.Join("dir", testName+".mp4")

	store := newFakeBulkStore(
		&models.AutoTagSubject{Path: path},
		&models.AutoTagSubject{Path: path},
		&models.AutoTagSubject{Path: path},
	)
	store.failOn = 2

	tagAll(t, newTestTagger(testEntities()), SceneSubjects(store))

	_, updated := store.update(1)
	assert.True(t, updated)
	_, updated = store.update(2)
	assert.False(t, updated)
	_, updated = store.update(3)
	assert.True(t, updated)

	// once for the batch, then once for each update
	assert.Equal(t, 4, store.calls)
}

func TestBulkTaggerMissingObjects(t *testing.T) {
	store := newFakeBulkStore(&models.AutoTagSubject{Path: filepath.Join("dir", testName+".mp4")})

	// objects that no longer exist are left out
	tagger := newTestTagger(testEntities())
	require.NoError(t, tagger.Tag(testCtx, tagger.Matcher.NewWorker(), SceneSubjects(store), []int{1, 2, 3}))

	assert.Len(t, store.applied, 1)
}
