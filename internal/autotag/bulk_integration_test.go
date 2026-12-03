//go:build integration
// +build integration

package autotag

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/sqlite"
	"github.com/stashapp/stash/pkg/txn"
)

// The tests in this file auto-tag a database that holds a variety of
// performers, studios, tags, scenes, images and galleries, and check what it
// holds afterwards.

var bulkTestCreatedAt = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

type bulkTestDB struct {
	db *sqlite.Database
	r  models.Repository

	performerIDs map[string]int
	studioIDs    map[string]int
	tagIDs       map[string]int
}

func newBulkTestDB(t *testing.T) *bulkTestDB {
	t.Helper()

	f, err := os.CreateTemp(t.TempDir(), "*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	ret := &bulkTestDB{
		db:           sqlite.NewDatabase(),
		performerIDs: make(map[string]int),
		studioIDs:    make(map[string]int),
		tagIDs:       make(map[string]int),
	}

	if err := ret.db.Open(f.Name()); err != nil {
		t.Fatalf("opening database: %v", err)
	}
	t.Cleanup(func() { _ = ret.db.Close() })

	ret.r = ret.db.Repository()

	if err := txn.WithTxn(testCtx, ret.db, ret.populate); err != nil {
		t.Fatalf("populating database: %v", err)
	}

	return ret
}

// bulkTestPath returns a relative path, which is what getOrCreateFolder
// supports.
func bulkTestPath(elem ...string) string {
	return filepath.Join(elem...)
}

func (d *bulkTestDB) populate(ctx context.Context) error {
	r := d.r

	for _, name := range []string{"Foo Bar", "Anna Lee", "J Lo", "Zed", "Ignored One"} {
		p := models.Performer{Name: name, IgnoreAutoTag: name == "Ignored One"}
		if err := r.Performer.Create(ctx, &models.CreatePerformerInput{Performer: &p}); err != nil {
			return err
		}
		d.performerIDs[name] = p.ID
	}

	for _, names := range [][]string{
		{"Acme", "ACM Films"},
		{"Bar Studio"},
		// an alias that isn't made of words
		{"Food Co", "a+b"},
		{"Lee"},
	} {
		s := models.NewCreateStudioInput()
		s.Name = names[0]
		s.Aliases = models.NewRelatedStrings(names[1:])
		if err := r.Studio.Create(ctx, &s); err != nil {
			return err
		}
		d.studioIDs[names[0]] = s.ID
	}

	for _, names := range [][]string{
		{"Outdoor", "outside"},
		{"POV"},
		{"Lee"},
		{"A Thing"},
	} {
		tag := models.Tag{Name: names[0], Aliases: models.NewRelatedStrings(names[1:])}
		if err := r.Tag.Create(ctx, &models.CreateTagInput{Tag: &tag}); err != nil {
			return err
		}
		d.tagIDs[names[0]] = tag.ID
	}

	newScene := func(path string, s *models.Scene) error {
		f, err := createSceneFile(ctx, path, r.Folder, r.File)
		if err != nil {
			return err
		}
		s.CreatedAt = bulkTestCreatedAt
		s.UpdatedAt = bulkTestCreatedAt
		return r.Scene.Create(ctx, s, []models.FileID{f.ID})
	}

	newImage := func(path string, i *models.Image) error {
		f, err := createImageFile(ctx, path, r.Folder, r.File)
		if err != nil {
			return err
		}
		i.CreatedAt = bulkTestCreatedAt
		i.UpdatedAt = bulkTestCreatedAt
		return r.Image.Create(ctx, &models.CreateImageInput{Image: i, FileIDs: []models.FileID{f.ID}})
	}

	newGallery := func(g *models.Gallery, fileIDs []models.FileID) error {
		g.CreatedAt = bulkTestCreatedAt
		g.UpdatedAt = bulkTestCreatedAt
		return r.Gallery.Create(ctx, &models.CreateGalleryInput{Gallery: g, FileIDs: fileIDs})
	}

	barStudio := d.studioIDs["Bar Studio"]

	scenes := []struct {
		path  string
		scene models.Scene
	}{
		{bulkTestPath("lib", "Foo Bar", "acme - outdoor 001.mp4"), models.Scene{}},
		{bulkTestPath("lib", "Foo Bar", "002.mp4"), models.Scene{}},
		{bulkTestPath("lib", "Foo Bar", "003 anna.lee.mp4"), models.Scene{}},
		{bulkTestPath("lib", "anna.lee", "j lo pov.mp4"), models.Scene{}},
		{bulkTestPath("lib", "none", "nothing.mp4"), models.Scene{}},
		{bulkTestPath("lib", "ignored one", "zed.mp4"), models.Scene{}},
		// the studio must not be changed
		{bulkTestPath("lib", "acme", "has studio.mp4"), models.Scene{StudioID: &barStudio}},
		// already has the performer, but not the tag
		{bulkTestPath("lib", "Foo Bar", "has performer pov.mp4"), models.Scene{
			PerformerIDs: models.NewRelatedIDs([]int{d.performerIDs["Foo Bar"]}),
		}},
		// already has everything that matches
		{bulkTestPath("lib", "zed", "has all outside.mp4"), models.Scene{
			PerformerIDs: models.NewRelatedIDs([]int{d.performerIDs["Zed"]}),
			TagIDs:       models.NewRelatedIDs([]int{d.tagIDs["Outdoor"]}),
		}},
		// the studio that is found last wins
		{bulkTestPath("lib", "acme", "bar studio", "lee.mp4"), models.Scene{}},
		{bulkTestPath("lib", "food", "a+b.mp4"), models.Scene{}},
		{bulkTestPath("lib", "a+b", "food.mp4"), models.Scene{}},
		{bulkTestPath("lib", "a thing", "a_thing.mp4"), models.Scene{}},
		// organized objects are not included by the task
		{bulkTestPath("lib", "Foo Bar", "organized pov.mp4"), models.Scene{Organized: true}},
	}

	for i := range scenes {
		if err := newScene(scenes[i].path, &scenes[i].scene); err != nil {
			return err
		}
	}

	images := []struct {
		path  string
		image models.Image
	}{
		{bulkTestPath("lib", "Foo Bar", "set (Acme)", "001.jpg"), models.Image{}},
		{bulkTestPath("lib", "Foo Bar", "set (Acme)", "002.jpg"), models.Image{}},
		{bulkTestPath("lib", "Foo Bar", "set (Acme)", "003 anna lee.jpg"), models.Image{}},
		{bulkTestPath("lib", "Foo Bar", "set (Acme)", "004 pov.jpg"), models.Image{StudioID: &barStudio}},
		{bulkTestPath("lib", "outside", "a+b", "zed.png"), models.Image{}},
		{bulkTestPath("lib", "outside", "a+b", "j.lo.png"), models.Image{
			TagIDs: models.NewRelatedIDs([]int{d.tagIDs["Outdoor"]}),
		}},
		{bulkTestPath("lib", "none", "001.jpg"), models.Image{}},
		{bulkTestPath("lib", "日本 anna lee", "ずed zed.jpg"), models.Image{}},
	}

	for i := range images {
		if err := newImage(images[i].path, &images[i].image); err != nil {
			return err
		}
	}

	// file-based galleries. The extension is not used to find candidates.
	for _, path := range []string{
		bulkTestPath("lib", "Foo Bar", "acme outdoor.zip"),
		bulkTestPath("lib", "Foo Bar", "gallery.pov"),
		bulkTestPath("lib", "pov", "gallery.pov"),
		bulkTestPath("lib", "none", "gallery.zip"),
	} {
		f, err := createGalleryFile(ctx, path, r.Folder, r.File)
		if err != nil {
			return err
		}
		if err := newGallery(&models.Gallery{}, []models.FileID{f.ID}); err != nil {
			return err
		}
	}

	// folder-based galleries
	for _, path := range []string{
		bulkTestPath("lib", "anna lee", "acme set.pov"),
		bulkTestPath("lib", "Foo Bar", "set (Acme)"),
	} {
		folder, err := getOrCreateFolder(ctx, r.Folder, path)
		if err != nil {
			return err
		}
		if err := newGallery(&models.Gallery{FolderID: &folder.ID}, nil); err != nil {
			return err
		}
	}

	// a gallery with no path can't be matched
	return newGallery(&models.Gallery{Title: "Foo Bar"}, nil)
}

// unorganizedIDs returns the IDs of the scenes, images and galleries that are
// not organized, which are those that the auto-tag task includes.
func (d *bulkTestDB) unorganizedIDs(t *testing.T) (scenes, images, galleries []int) {
	t.Helper()

	if err := txn.WithReadTxn(testCtx, d.db, func(ctx context.Context) error {
		ss, err := d.r.Scene.All(ctx)
		if err != nil {
			return err
		}
		for _, s := range ss {
			if !s.Organized {
				scenes = append(scenes, s.ID)
			}
		}

		ii, err := d.r.Image.All(ctx)
		if err != nil {
			return err
		}
		for _, i := range ii {
			if !i.Organized {
				images = append(images, i.ID)
			}
		}

		gg, err := d.r.Gallery.All(ctx)
		if err != nil {
			return err
		}
		for _, g := range gg {
			if !g.Organized {
				galleries = append(galleries, g.ID)
			}
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return
}

// tagInBulk auto-tags the objects that are not organized, as the auto-tag
// task does when it is run for all performers, studios and tags.
func (d *bulkTestDB) tagInBulk(t *testing.T, performers, studios, tags bool) {
	t.Helper()

	r := d.r

	// only what is being matched is loaded
	entities := match.BulkEntities{CandidatesByPrefix: true}
	if err := txn.WithReadTxn(testCtx, d.db, func(ctx context.Context) error {
		var err error
		if performers {
			if entities.Performers, err = match.AutoTagPerformers(ctx, r.Performer); err != nil {
				return err
			}
		}
		if studios {
			if entities.Studios, err = match.AutoTagStudios(ctx, r.Studio); err != nil {
				return err
			}
		}
		if tags {
			if entities.Tags, err = match.AutoTagTags(ctx, r.Tag); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("loading: %v", err)
	}

	tagger := &BulkTagger{
		TxnManager: r.TxnManager,
		Matcher:    match.NewBulkMatcher(entities),
		Performers: performers,
		Studios:    studios,
		Tags:       tags,
	}
	worker := tagger.Matcher.NewWorker()

	sceneIDs, imageIDs, galleryIDs := d.unorganizedIDs(t)

	for _, s := range []struct {
		subjects BulkSubjects
		ids      []int
	}{
		{SceneSubjects(r.Scene.(models.AutoTagBulkReaderWriter)), sceneIDs},
		{ImageSubjects(r.Image.(models.AutoTagBulkReaderWriter)), imageIDs},
		{GallerySubjects(r.Gallery.(models.AutoTagBulkReaderWriter)), galleryIDs},
	} {
		// in more than one batch
		half := len(s.ids) / 2
		for _, ids := range [][]int{s.ids[:half], s.ids[half:]} {
			if err := tagger.Tag(testCtx, worker, s.subjects, ids); err != nil {
				t.Fatalf("tagging %ss in bulk: %v", s.subjects.Type, err)
			}
		}
	}
}

// bulkTestState describes the performers, studio and tags of every object,
// and whether each has been updated.
func (d *bulkTestDB) state(t *testing.T) map[string]string {
	t.Helper()

	ret := make(map[string]string)

	describe := func(performerIDs []int, tagIDs []int, studioID *int, updatedAt time.Time) string {
		slices.Sort(performerIDs)
		slices.Sort(tagIDs)

		studio := 0
		if studioID != nil {
			studio = *studioID
		}

		return fmt.Sprintf("performers=%v tags=%v studio=%d updated=%v", performerIDs, tagIDs, studio, !updatedAt.Equal(bulkTestCreatedAt))
	}

	if err := txn.WithReadTxn(testCtx, d.db, func(ctx context.Context) error {
		r := d.r

		scenes, err := r.Scene.All(ctx)
		if err != nil {
			return err
		}
		for _, s := range scenes {
			if err := s.LoadPerformerIDs(ctx, r.Scene); err != nil {
				return err
			}
			if err := s.LoadTagIDs(ctx, r.Scene); err != nil {
				return err
			}
			ret["scene "+s.DisplayName()] = describe(s.PerformerIDs.List(), s.TagIDs.List(), s.StudioID, s.UpdatedAt)
		}

		images, err := r.Image.All(ctx)
		if err != nil {
			return err
		}
		for _, i := range images {
			if err := i.LoadPerformerIDs(ctx, r.Image); err != nil {
				return err
			}
			if err := i.LoadTagIDs(ctx, r.Image); err != nil {
				return err
			}
			ret["image "+i.DisplayName()] = describe(i.PerformerIDs.List(), i.TagIDs.List(), i.StudioID, i.UpdatedAt)
		}

		galleries, err := r.Gallery.All(ctx)
		if err != nil {
			return err
		}
		for _, g := range galleries {
			if err := g.LoadPerformerIDs(ctx, r.Gallery); err != nil {
				return err
			}
			if err := g.LoadTagIDs(ctx, r.Gallery); err != nil {
				return err
			}
			ret["gallery "+g.DisplayName()] = describe(g.PerformerIDs.List(), g.TagIDs.List(), g.StudioID, g.UpdatedAt)
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return ret
}

func assertSameBulkTestState(t *testing.T, want, got map[string]string) {
	t.Helper()

	if len(want) != len(got) {
		t.Errorf("expected %d objects, got %d", len(want), len(got))
	}

	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		if want[name] != got[name] {
			t.Errorf("%s:\n  want: %s\n  got:  %s", name, want[name], got[name])
		}
	}
}

// bulkTestObject describes an object in the test database: what it has to
// begin with, and what auto-tagging is expected to add to it.
type bulkTestObject struct {
	object string

	hasPerformers []string
	hasTags       []string
	hasStudio     string

	addPerformers []string
	addTags       []string
	addStudio     string
}

// bulkTestObjects returns every object in the test database.
func bulkTestObjects() []bulkTestObject {
	scene := func(elem ...string) string { return "scene " + bulkTestPath(elem...) }
	image := func(elem ...string) string { return "image " + bulkTestPath(elem...) }
	gallery := func(elem ...string) string { return "gallery " + bulkTestPath(elem...) }

	return []bulkTestObject{
		{object: scene("lib", "Foo Bar", "acme - outdoor 001.mp4"), addPerformers: []string{"Foo Bar"}, addTags: []string{"Outdoor"}, addStudio: "Acme"},
		{object: scene("lib", "Foo Bar", "002.mp4"), addPerformers: []string{"Foo Bar"}},
		{object: scene("lib", "Foo Bar", "003 anna.lee.mp4"), addPerformers: []string{"Foo Bar", "Anna Lee"}, addTags: []string{"Lee"}, addStudio: "Lee"},
		{object: scene("lib", "anna.lee", "j lo pov.mp4"), addPerformers: []string{"Anna Lee", "J Lo"}, addTags: []string{"POV", "Lee"}, addStudio: "Lee"},
		{object: scene("lib", "none", "nothing.mp4")},
		// the performer in the directory is set to be ignored
		{object: scene("lib", "ignored one", "zed.mp4"), addPerformers: []string{"Zed"}},
		{object: scene("lib", "acme", "has studio.mp4"), hasStudio: "Bar Studio"},
		{object: scene("lib", "Foo Bar", "has performer pov.mp4"), hasPerformers: []string{"Foo Bar"}, addTags: []string{"POV"}},
		{object: scene("lib", "zed", "has all outside.mp4"), hasPerformers: []string{"Zed"}, hasTags: []string{"Outdoor"}},
		// the studio that is found last
		{object: scene("lib", "acme", "bar studio", "lee.mp4"), addTags: []string{"Lee"}, addStudio: "Lee"},
		// an alias that is only found where the studio is a candidate
		{object: scene("lib", "food", "a+b.mp4"), addStudio: "Food Co"},
		{object: scene("lib", "a+b", "food.mp4"), addStudio: "Food Co"},
		{object: scene("lib", "a thing", "a_thing.mp4"), addTags: []string{"A Thing"}},
		// not included, as it is organized
		{object: scene("lib", "Foo Bar", "organized pov.mp4")},

		{object: image("lib", "Foo Bar", "set (Acme)", "001.jpg"), addPerformers: []string{"Foo Bar"}, addStudio: "Acme"},
		{object: image("lib", "Foo Bar", "set (Acme)", "002.jpg"), addPerformers: []string{"Foo Bar"}, addStudio: "Acme"},
		{object: image("lib", "Foo Bar", "set (Acme)", "003 anna lee.jpg"), addPerformers: []string{"Foo Bar", "Anna Lee"}, addTags: []string{"Lee"}, addStudio: "Lee"},
		{object: image("lib", "Foo Bar", "set (Acme)", "004 pov.jpg"), hasStudio: "Bar Studio", addPerformers: []string{"Foo Bar"}, addTags: []string{"POV"}},
		// the studio with the alias a+b is not a candidate
		{object: image("lib", "outside", "a+b", "zed.png"), addPerformers: []string{"Zed"}, addTags: []string{"Outdoor"}},
		{object: image("lib", "outside", "a+b", "j.lo.png"), hasTags: []string{"Outdoor"}, addPerformers: []string{"J Lo"}},
		{object: image("lib", "none", "001.jpg")},
		{object: image("lib", "日本 anna lee", "ずed zed.jpg"), addPerformers: []string{"Anna Lee", "Zed"}, addTags: []string{"Lee"}, addStudio: "Lee"},

		{object: gallery("lib", "Foo Bar", "acme outdoor.zip"), addPerformers: []string{"Foo Bar"}, addTags: []string{"Outdoor"}, addStudio: "Acme"},
		// the extension of a gallery that is a file is not used to find
		// its candidates
		{object: gallery("lib", "Foo Bar", "gallery.pov"), addPerformers: []string{"Foo Bar"}},
		{object: gallery("lib", "pov", "gallery.pov"), addTags: []string{"POV"}},
		{object: gallery("lib", "none", "gallery.zip")},
		// but that of a gallery that is a folder is
		{object: gallery("lib", "anna lee", "acme set.pov"), addPerformers: []string{"Anna Lee"}, addTags: []string{"POV", "Lee"}, addStudio: "Acme"},
		{object: gallery("lib", "Foo Bar", "set (Acme)"), addPerformers: []string{"Foo Bar"}, addStudio: "Acme"},
		// a gallery with no path, which is known by its title
		{object: "gallery Foo Bar"},
	}
}

// expectedState returns the state that the database is expected to be in
// after auto-tagging with what is selected.
func (d *bulkTestDB) expectedState(performers, studios, tags bool) map[string]string {
	ids := func(m map[string]int, names ...[]string) []int {
		ret := []int{}
		for _, nn := range names {
			for _, n := range nn {
				ret = append(ret, m[n])
			}
		}
		slices.Sort(ret)
		return ret
	}

	ret := make(map[string]string)
	for _, o := range bulkTestObjects() {
		performerNames := [][]string{o.hasPerformers}
		tagNames := [][]string{o.hasTags}
		studio := o.hasStudio
		updated := false

		if performers && len(o.addPerformers) > 0 {
			performerNames = append(performerNames, o.addPerformers)
			updated = true
		}
		if tags && len(o.addTags) > 0 {
			tagNames = append(tagNames, o.addTags)
			updated = true
		}
		if studios && o.addStudio != "" {
			studio = o.addStudio
			updated = true
		}

		studioID := 0
		if studio != "" {
			studioID = d.studioIDs[studio]
		}

		ret[o.object] = fmt.Sprintf("performers=%v tags=%v studio=%d updated=%v", ids(d.performerIDs, performerNames...), ids(d.tagIDs, tagNames...), studioID, updated)
	}

	return ret
}

func TestBulkTaggerResults(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		performers, studios, tags bool
	}{
		{"all", true, true, true},
		{"performers", true, false, false},
		{"studios", false, true, false},
		{"tags", false, false, true},
		{"performers and tags", true, false, true},
		{"nothing", false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newBulkTestDB(t)

			// nothing has been updated to begin with
			assertSameBulkTestState(t, d.expectedState(false, false, false), d.state(t))

			d.tagInBulk(t, tt.performers, tt.studios, tt.tags)

			assertSameBulkTestState(t, d.expectedState(tt.performers, tt.studios, tt.tags), d.state(t))
		})
	}
}

func TestBulkTaggerIsIdempotent(t *testing.T) {
	d := newBulkTestDB(t)
	d.tagInBulk(t, true, true, true)

	// a second run has nothing to add, so must not update anything. The
	// state only records whether an object has been updated at all, so
	// compare the times that the objects were updated.
	updatedAt := func() map[string]time.Time {
		ret := make(map[string]time.Time)
		if err := txn.WithReadTxn(testCtx, d.db, func(ctx context.Context) error {
			scenes, err := d.r.Scene.All(ctx)
			if err != nil {
				return err
			}
			for _, s := range scenes {
				ret[fmt.Sprintf("scene %d", s.ID)] = s.UpdatedAt
			}

			images, err := d.r.Image.All(ctx)
			if err != nil {
				return err
			}
			for _, i := range images {
				ret[fmt.Sprintf("image %d", i.ID)] = i.UpdatedAt
			}

			galleries, err := d.r.Gallery.All(ctx)
			if err != nil {
				return err
			}
			for _, g := range galleries {
				ret[fmt.Sprintf("gallery %d", g.ID)] = g.UpdatedAt
			}

			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return ret
	}

	state := d.state(t)
	times := updatedAt()

	// timestamps are stored to the second
	time.Sleep(1100 * time.Millisecond)

	d.tagInBulk(t, true, true, true)

	assertSameBulkTestState(t, state, d.state(t))

	for name, was := range times {
		if now := updatedAt()[name]; !now.Equal(was) {
			t.Errorf("%s was updated by the second run", name)
		}
	}
}

// TestBulkTaggerLockedFields checks that the fields of a scene that are locked
// in the database are left as they are, and that its other fields are tagged.
func TestBulkTaggerLockedFields(t *testing.T) {
	// the path of this scene matches a performer, a studio and a tag
	path := bulkTestPath("lib", "Foo Bar", "acme - outdoor 001.mp4")

	for _, locked := range [][]models.SceneLockableField{
		{},
		{models.SceneLockableFieldPerformers},
		{models.SceneLockableFieldStudio},
		{models.SceneLockableFieldTags},
		{models.SceneLockableFieldPerformers, models.SceneLockableFieldStudio, models.SceneLockableFieldTags},
		// not a field that is auto-tagged
		{models.SceneLockableFieldTitle},
	} {
		t.Run(fmt.Sprint(locked), func(t *testing.T) {
			d := newBulkTestDB(t)

			var id int
			if err := txn.WithTxn(testCtx, d.db, func(ctx context.Context) error {
				scenes, err := d.r.Scene.All(ctx)
				if err != nil {
					return err
				}
				i := slices.IndexFunc(scenes, func(s *models.Scene) bool { return s.Path == path })
				if i < 0 {
					return fmt.Errorf("scene %q not found", path)
				}
				id = scenes[i].ID

				_, err = d.r.Scene.UpdatePartial(ctx, id, models.ScenePartial{
					LockedFields: &models.UpdateValues[models.SceneLockableField]{
						Values: locked,
						Mode:   models.RelationshipUpdateModeSet,
					},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			d.tagInBulk(t, true, true, true)

			if err := txn.WithReadTxn(testCtx, d.db, func(ctx context.Context) error {
				s, err := d.r.Scene.Find(ctx, id)
				if err != nil {
					return err
				}
				if err := s.LoadPerformerIDs(ctx, d.r.Scene); err != nil {
					return err
				}
				if err := s.LoadTagIDs(ctx, d.r.Scene); err != nil {
					return err
				}

				for field, tagged := range map[models.SceneLockableField]bool{
					models.SceneLockableFieldPerformers: len(s.PerformerIDs.List()) > 0,
					models.SceneLockableFieldStudio:     s.StudioID != nil,
					models.SceneLockableFieldTags:       len(s.TagIDs.List()) > 0,
				} {
					if want := !slices.Contains(locked, field); tagged != want {
						t.Errorf("%s: tagged = %v, want %v", field, tagged, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
