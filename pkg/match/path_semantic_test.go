package match

import (
	"context"
	"slices"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/mocks"
	"github.com/stretchr/testify/mock"
)

// Path-matching semantic tests, using the generated testify mocks in
// pkg/models/mocks. Each case is run through the two ways that a path is
// matched: PathTo{Performers,Studio,Tags}, which query for the candidates for
// each path, and a BulkMatcher, which holds all of the entities.

// --- mock setup helpers ---

// autoTagFilter matches the filter used to load the entities that are
// auto-tagged: IgnoreAutoTag=false. singleLetterFilter matches the filter
// the single-letter-cache path passes: a regex in Name. Keeping them
// disjoint means testify will route each Query call to the right stub
// regardless of declaration order.
func performerAutoTagFilter() interface{} {
	return mock.MatchedBy(func(f *models.PerformerFilterType) bool {
		return f != nil && f.IgnoreAutoTag != nil && !*f.IgnoreAutoTag
	})
}
func performerSingleLetterFilter() interface{} {
	return mock.MatchedBy(func(f *models.PerformerFilterType) bool {
		return f != nil && f.Name != nil
	})
}
func studioAutoTagFilter() interface{} {
	return mock.MatchedBy(func(f *models.StudioFilterType) bool {
		return f != nil && f.IgnoreAutoTag != nil && !*f.IgnoreAutoTag
	})
}
func studioSingleLetterFilter() interface{} {
	return mock.MatchedBy(func(f *models.StudioFilterType) bool {
		return f != nil && f.Name != nil
	})
}
func tagAutoTagFilter() interface{} {
	return mock.MatchedBy(func(f *models.TagFilterType) bool {
		return f != nil && f.IgnoreAutoTag != nil && !*f.IgnoreAutoTag
	})
}
func tagSingleLetterFilter() interface{} {
	return mock.MatchedBy(func(f *models.TagFilterType) bool {
		return f != nil && f.Name != nil
	})
}

// primePerformerMock sets up a PerformerReaderWriter to serve both the
// per-path functions (QueryForAutoTag returns all non-ignored; single-letter
// Query returns nothing) and loading for a BulkMatcher (Query with the
// IgnoreAutoTag filter returns all non-ignored). All expectations are
// .Maybe() because which ones fire depends on how the test matches.
func primePerformerMock(m *mocks.PerformerReaderWriter, performers []*models.Performer) {
	var nonIgnored []*models.Performer
	for _, p := range performers {
		if !p.IgnoreAutoTag {
			nonIgnored = append(nonIgnored, p)
		}
	}
	m.On("QueryForAutoTag", mock.Anything, mock.Anything).Return(nonIgnored, nil).Maybe()
	m.On("Query", mock.Anything, performerAutoTagFilter(), mock.Anything).Return(nonIgnored, len(nonIgnored), nil).Maybe()
	m.On("Query", mock.Anything, performerSingleLetterFilter(), mock.Anything).Return(nil, 0, nil).Maybe()
}

func primeStudioMock(m *mocks.StudioReaderWriter, studios []*models.Studio, aliases map[int][]string) {
	var nonIgnored []*models.Studio
	for _, s := range studios {
		if !s.IgnoreAutoTag {
			nonIgnored = append(nonIgnored, s)
		}
	}
	m.On("QueryForAutoTag", mock.Anything, mock.Anything).Return(nonIgnored, nil).Maybe()
	m.On("Query", mock.Anything, studioAutoTagFilter(), mock.Anything).Return(nonIgnored, len(nonIgnored), nil).Maybe()
	m.On("Query", mock.Anything, studioSingleLetterFilter(), mock.Anything).Return(nil, 0, nil).Maybe()
	for _, s := range studios {
		m.On("GetAliases", mock.Anything, s.ID).Return(aliases[s.ID], nil).Maybe()
	}
}

func primeTagMock(m *mocks.TagReaderWriter, tags []*models.Tag, aliases map[int][]string) {
	var nonIgnored []*models.Tag
	for _, t := range tags {
		if !t.IgnoreAutoTag {
			nonIgnored = append(nonIgnored, t)
		}
	}
	m.On("QueryForAutoTag", mock.Anything, mock.Anything).Return(nonIgnored, nil).Maybe()
	m.On("Query", mock.Anything, tagAutoTagFilter(), mock.Anything).Return(nonIgnored, len(nonIgnored), nil).Maybe()
	m.On("Query", mock.Anything, tagSingleLetterFilter(), mock.Anything).Return(nil, 0, nil).Maybe()
	for _, t := range tags {
		m.On("GetAliases", mock.Anything, t.ID).Return(aliases[t.ID], nil).Maybe()
	}
}

// --- helpers ---

func perfIDs(ps []*models.Performer) []int {
	ids := make([]int, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	return ids
}

func tagIDs(ts []*models.Tag) []int {
	ids := make([]int, 0, len(ts))
	for _, t := range ts {
		ids = append(ids, t.ID)
	}
	slices.Sort(ids)
	return ids
}

func studioID(s *models.Studio) int {
	if s == nil {
		return 0
	}
	return s.ID
}

// sameIDs compares IDs, where having none is the same as nil.
func sameIDs(got, want []int) bool {
	return (len(got) == 0 && len(want) == 0) || slices.Equal(got, want)
}

// pathMatchFunc matches a path, returning the IDs of the performers and tags
// that it matches, and the ID of the studio, or 0.
type pathMatchFunc func(t *testing.T, path string) (performers []int, studio int, tags []int)

// pathMatchers returns each of the ways of matching a path against the
// entities that the mocks in the database have been primed with. Only the
// kinds of entity that are asked for are matched.
func pathMatchers(t *testing.T, db *mocks.Database, performers, studios, tags bool) map[string]pathMatchFunc {
	t.Helper()
	ctx := context.Background()

	var entities BulkEntities
	var err error

	if performers {
		if entities.Performers, err = AutoTagPerformers(ctx, db.Performer); err != nil {
			t.Fatal(err)
		}
	}
	if studios {
		if entities.Studios, err = AutoTagStudios(ctx, db.Studio); err != nil {
			t.Fatal(err)
		}
	}
	if tags {
		if entities.Tags, err = AutoTagTags(ctx, db.Tag); err != nil {
			t.Fatal(err)
		}
	}

	perPath := func(cache *Cache) pathMatchFunc {
		return func(t *testing.T, path string) (performerIDs []int, studio int, tagIDList []int) {
			t.Helper()

			if performers {
				got, err := PathToPerformers(ctx, path, db.Performer, cache, false)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				performerIDs = perfIDs(got)
			}
			if studios {
				got, err := PathToStudio(ctx, path, db.Studio, cache, false)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				studio = studioID(got)
			}
			if tags {
				got, err := PathToTags(ctx, path, db.Tag, cache, false)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				tagIDList = tagIDs(got)
			}

			return
		}
	}

	bulk := func(candidatesByPrefix bool) pathMatchFunc {
		e := entities
		e.CandidatesByPrefix = candidatesByPrefix
		worker := NewBulkMatcher(e).NewWorker()

		return func(t *testing.T, path string) ([]int, int, []int) {
			got := worker.Match(path, false, true)
			return perfIDs(got.Performers), studioID(got.Studio), tagIDs(got.Tags)
		}
	}

	return map[string]pathMatchFunc{
		"per path":                   perPath(nil),
		"per path with cache":        perPath(&Cache{}),
		"bulk":                       bulk(false),
		"bulk, candidates by prefix": bulk(true),
	}
}

// --- tests ---

func TestPathToPerformers_Semantics(t *testing.T) {
	t.Parallel()

	alice := &models.Performer{ID: 1, Name: "alice smith"}
	bob := &models.Performer{ID: 2, Name: "bob jones"}
	unicodeP := &models.Performer{ID: 3, Name: "伏字"}
	ignored := &models.Performer{ID: 4, Name: "ignored person", IgnoreAutoTag: true}
	substr := &models.Performer{ID: 5, Name: "ali"} // substring of "alice" - should NOT match "alice smith.jpg"
	xman := &models.Performer{ID: 6, Name: "X Man"}

	performers := []*models.Performer{alice, bob, unicodeP, ignored, substr, xman}
	db := mocks.NewDatabase()
	primePerformerMock(db.Performer, performers)

	tests := []struct {
		name    string
		path    string
		wantIDs []int
	}{
		{"plain name match", "/media/alice smith.jpg", []int{1}},
		{"separator variants", "/media/alice.smith.jpg", []int{1}},
		{"separator variants 2", "/media/alice_smith.jpg", []int{1}},
		{"no separator", "/media/alicesmith.jpg", []int{1}},
		{"in directory", "/media/alice smith/001.jpg", []int{1}},
		{"multiple matches", "/media/alice smith and bob jones.jpg", []int{1, 2}},
		{"in directory and file name", "/media/bob jones/alice smith.jpg", []int{1, 2}},
		{"not across directories", "/media/alice/smith.jpg", nil},
		{"case insensitive", "/media/ALICE SMITH.jpg", []int{1}},
		{"unicode", "/media/伏字.jpg", []int{3}},
		{"ignore_auto_tag skipped", "/media/ignored person.jpg", nil},
		{"no substring match", "/media/alicent.jpg", nil},
		{"short name does NOT match inside longer", "/media/alice smith.jpg", []int{1}}, // 'ali' should not match
		{"short name matches exact", "/media/ali.jpg", []int{5}},
		// a name that starts with a single-letter word doesn't begin with
		// the first two characters of a word in the path
		{"single letter first word", "/media/X Man.mp4", []int{6}},
		{"single letter first word in directory", "/media/x.man/001.mp4", []int{6}},
		{"no match", "/media/nobody here.jpg", nil},
	}

	for name, match := range pathMatchers(t, db, true, false, false) {
		for _, tt := range tests {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				// twice, since matching keeps state between paths
				for i := 0; i < 2; i++ {
					if got, _, _ := match(t, tt.path); !sameIDs(got, tt.wantIDs) {
						t.Errorf("got %v, want %v", got, tt.wantIDs)
					}
				}
			})
		}
	}
}

func TestPathToStudio_Semantics(t *testing.T) {
	t.Parallel()

	s1 := &models.Studio{ID: 1, Name: "first studio"}
	s2 := &models.Studio{ID: 2, Name: "second"}
	s3 := &models.Studio{ID: 3, Name: "third", IgnoreAutoTag: true}
	// a studio whose name shares no prefix with its aliases must be
	// reachable by alias prefix
	s4 := &models.Studio{ID: 4, Name: "Acme Corp"}
	// two aliases with the same prefix as the name
	s5 := &models.Studio{ID: 5, Name: "Primary Name"}

	studios := []*models.Studio{s1, s2, s3, s4, s5}
	aliases := map[int][]string{
		2: {"second alias"},
		4: {"Widgets Inc"},
		5: {"Primary Nickname", "Primary Alt"},
	}
	db := mocks.NewDatabase()
	primeStudioMock(db.Studio, studios, aliases)

	tests := []struct {
		name   string
		path   string
		wantID int // 0 == no match
	}{
		{"primary name", "/first studio/scene.mp4", 1},
		{"alias matches", "/second alias/scene.mp4", 2},
		{"ignore_auto_tag studio skipped", "/third/scene.mp4", 0},
		{"multiple matches - rightmost wins", "/first studio/second/scene.mp4", 2},
		{"multiple matches - rightmost wins, in file name", "/second/first studio.mp4", 1},
		{"multiple matches - rightmost alias wins", "/first studio/x/second alias.mp4", 2},
		{"alias with different prefix to name", "/media/Widgets Inc/scene.mp4", 4},
		{"alias with same prefix as name", "/media/primary alt/scene.mp4", 5},
		{"other alias with same prefix as name", "/media/primary.nickname.mp4", 5},
		{"no match", "/unknown/scene.mp4", 0},
	}

	for name, match := range pathMatchers(t, db, false, true, false) {
		for _, tt := range tests {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				for i := 0; i < 2; i++ {
					if _, got, _ := match(t, tt.path); got != tt.wantID {
						t.Errorf("got %d, want %d", got, tt.wantID)
					}
				}
			})
		}
	}
}

func TestPathToTags_Semantics(t *testing.T) {
	t.Parallel()

	t1 := &models.Tag{ID: 1, Name: "anime"}
	t2 := &models.Tag{ID: 2, Name: "docs"}
	t3 := &models.Tag{ID: 3, Name: "skip me", IgnoreAutoTag: true}
	t4 := &models.Tag{ID: 4, Name: "nature"}

	tags := []*models.Tag{t1, t2, t3, t4}
	aliases := map[int][]string{
		2: {"documentary"},
		// an alias with a different prefix to the name
		4: {"film"},
	}
	db := mocks.NewDatabase()
	primeTagMock(db.Tag, tags, aliases)

	tests := []struct {
		name    string
		path    string
		wantIDs []int
	}{
		{"name match", "/media/anime/x.mp4", []int{1}},
		{"alias match", "/media/documentary/x.mp4", []int{2}},
		{"name and alias match", "/media/docs/documentary.mp4", []int{2}},
		{"multiple matches", "/media/anime-documentary/x.mp4", []int{1, 2}},
		{"alias with different prefix to name", "/media/film/x.mp4", []int{4}},
		{"ignore_auto_tag skipped", "/media/skip me/x.mp4", nil},
		{"no match", "/media/comedy/x.mp4", nil},
	}

	for name, match := range pathMatchers(t, db, false, false, true) {
		for _, tt := range tests {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				for i := 0; i < 2; i++ {
					if _, _, got := match(t, tt.path); !sameIDs(got, tt.wantIDs) {
						t.Errorf("got %v, want %v", got, tt.wantIDs)
					}
				}
			})
		}
	}
}
