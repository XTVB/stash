package match

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stashapp/stash/pkg/models"
)

// bulkTestEntities returns performers, studios and tags with the given
// names. Each of studios and tags is a name followed by its aliases. The IDs
// are the position in the list, from 1.
func bulkTestEntities(performers []string, studios [][]string, tags [][]string) BulkEntities {
	var ret BulkEntities

	for i, name := range performers {
		ret.Performers = append(ret.Performers, &models.Performer{ID: i + 1, Name: name})
	}

	for i, names := range studios {
		ret.Studios = append(ret.Studios, BulkStudio{
			Studio:  &models.Studio{ID: i + 1, Name: names[0]},
			Aliases: names[1:],
		})
	}

	for i, names := range tags {
		ret.Tags = append(ret.Tags, BulkTag{
			Tag:     &models.Tag{ID: i + 1, Name: names[0]},
			Aliases: names[1:],
		})
	}

	return ret
}

// bulkWant is what a path is expected to match: the IDs of the performers
// and tags, and the ID of the studio, or 0.
type bulkWant struct {
	performers []int
	studio     int
	tags       []int
}

func TestBulkMatcher(t *testing.T) {
	sep := string(filepath.Separator)
	p := func(elem ...string) string {
		return sep + strings.Join(elem, sep)
	}

	entities := bulkTestEntities(
		[]string{"Foo Bar", "Baz", "J Lo", "Anna", "x", "(Paren)"},
		[][]string{
			{"Acme"},
			{"Acme Films", "AF"},
			// an alias that doesn't begin with two letters or digits
			{"Food Co", "a+b"},
			// a name that contains the path separator
			{"One" + sep + "Two"},
			{"Barn"},
		},
		[][]string{
			{"Outdoor", "outside"},
			{"POV"},
			{"A Tag"},
			{"jpg"},
			// leading and trailing spaces
			{" Padded"},
			{"Trailing "},
		},
	)

	for _, tc := range []struct {
		path    string
		trimExt bool

		// want is what the path matches when every entity is matched
		// against it
		want bulkWant
		// byPrefix is what it matches when only its candidates are,
		// where that is different
		byPrefix *bulkWant
	}{
		{path: ""},
		{path: sep},
		{path: "foo bar.mp4", want: bulkWant{performers: []int{1}}},
		{path: p("foo bar.mp4"), want: bulkWant{performers: []int{1}}},
		{path: p("FOO BAR.MP4"), want: bulkWant{performers: []int{1}}},
		{path: p("lib", "Foo Bar", "001.mp4"), want: bulkWant{performers: []int{1}}},
		{path: p("lib", "Foo Bar", "002.mp4"), want: bulkWant{performers: []int{1}}},
		{path: p("lib", "Foo Bar", "baz 003.mp4"), want: bulkWant{performers: []int{1, 2}}},
		{path: p("lib", "foo.bar", "j lo.mp4"), want: bulkWant{performers: []int{1, 3}}},
		{path: p("lib", "j lo", "baz.mp4"), want: bulkWant{performers: []int{2, 3}}},
		{path: p("lib", "foobar", "j.lo_baz.mp4"), want: bulkWant{performers: []int{1, 2, 3}}},

		// a name is not found across directories, or within a word
		{path: p("lib", "Foo", "Bar.mp4")},
		{path: p("lib", "j", "lo.mp4")},
		{path: p("lib", "foo bars", "bazz.mp4")},
		{path: p("lib", "afoo bar", "1baz.mp4")},

		// non-ASCII letters are part of words
		{path: p("lib", "Ánna", "anna.mp4"), want: bulkWant{performers: []int{4}}},
		{path: p("lib", "日本 anna", "001.mp4"), want: bulkWant{performers: []int{4}}},
		{path: p("lib", "日本anna", "001.mp4")},
		{path: p("lib", "annaé", "001.mp4")},

		// names that don't begin with two letters or digits are not
		// candidates for any path
		{
			path:     p("lib", "x", "001.mp4"),
			want:     bulkWant{performers: []int{5}},
			byPrefix: &bulkWant{},
		},
		{
			path:     p("lib", "foo bar", "(paren) x.mp4"),
			want:     bulkWant{performers: []int{1, 5, 6}},
			byPrefix: &bulkWant{performers: []int{1}},
		},

		// the studio that is found furthest along the path
		{path: p("lib", "acme", "001.mp4"), want: bulkWant{studio: 1}},
		{path: p("lib", "acme", "barn", "001.mp4"), want: bulkWant{studio: 5}},
		{path: p("lib", "barn", "acme.mp4"), want: bulkWant{studio: 1}},
		{path: p("lib", "acme", "af.mp4"), want: bulkWant{studio: 2}},
		{path: p("lib", "af", "barn acme.mp4"), want: bulkWant{studio: 1}},
		{path: p("lib", "acme barn acme", "af", "001.mp4"), want: bulkWant{studio: 2}},

		// the alias is only found where the studio is a candidate by
		// its name
		{path: p("lib", "food", "a+b.mp4"), want: bulkWant{studio: 3}},
		{path: p("lib", "a+b", "food.mp4"), want: bulkWant{studio: 3}},
		{
			path:     p("lib", "a+b", "001.mp4"),
			want:     bulkWant{studio: 3},
			byPrefix: &bulkWant{},
		},

		// a name with the path separator in it
		{path: p("lib", "one", "two.mp4"), want: bulkWant{studio: 4}},
		{path: p("lib", "one", "two", "three.mp4"), want: bulkWant{studio: 4}},
		{path: p("lib", "one two.mp4")},

		// aliases of tags
		{path: p("lib", "outside", "pov", "a tag.mp4"), want: bulkWant{tags: []int{1, 2, 3}}},
		{path: p("lib", "outdoor.pov"), want: bulkWant{tags: []int{1, 2}}},
		{path: p("lib", "a.tag", "outdoor outside.mp4"), want: bulkWant{tags: []int{1, 3}}},

		// names with leading and trailing spaces
		{
			path:     p("lib", "pad", " padded.mp4"),
			want:     bulkWant{tags: []int{5}},
			byPrefix: &bulkWant{},
		},
		{path: p("lib", "trailing", "001.mp4"), want: bulkWant{tags: []int{6}}},
		{path: p("lib", "trailing-.mp4"), want: bulkWant{tags: []int{6}}},

		// the extension is part of the path
		{path: p("lib", "001.jpg"), want: bulkWant{tags: []int{4}}},
		{path: p("lib", "jpg", "001.png"), want: bulkWant{tags: []int{4}}},
		{path: p("lib", "001.barn"), want: bulkWant{studio: 5}},
		// but it doesn't make an entity a candidate when it is trimmed
		{
			path:     p("lib", "001.jpg"),
			trimExt:  true,
			want:     bulkWant{tags: []int{4}},
			byPrefix: &bulkWant{},
		},
		{
			path:     p("lib", "001.barn"),
			trimExt:  true,
			want:     bulkWant{studio: 5},
			byPrefix: &bulkWant{},
		},
		// unless something else in the path does
		{path: p("lib", "jpg", "001.png"), trimExt: true, want: bulkWant{tags: []int{4}}},
		{path: p("lib", "bars", "001.barn"), trimExt: true, want: bulkWant{studio: 5}},
		{path: p("lib", "001 barn.barn"), trimExt: true, want: bulkWant{studio: 5}},
		{path: p("lib", "foo bar", "pov.x"), trimExt: true, want: bulkWant{performers: []int{1, 5}, tags: []int{2}}, byPrefix: &bulkWant{performers: []int{1}, tags: []int{2}}},
	} {
		for _, byPrefix := range []bool{false, true} {
			want := tc.want
			if byPrefix && tc.byPrefix != nil {
				want = *tc.byPrefix
			}

			t.Run(fmt.Sprintf("%q trimExt=%v byPrefix=%v", tc.path, tc.trimExt, byPrefix), func(t *testing.T) {
				e := entities
				e.CandidatesByPrefix = byPrefix

				// with a new worker, and with one that has matched other
				// paths in the same directory, and in others
				fresh := NewBulkMatcher(e).NewWorker()
				used := NewBulkMatcher(e).NewWorker()
				used.Match(tc.path+"x", false, true)
				used.Match(filepath.Join(filepath.Dir(tc.path), "foo bar acme pov"), true, true)
				used.Match(p("other", "anna", "barn.jpg"), false, true)

				for name, w := range map[string]*BulkWorker{"new worker": fresh, "used worker": used} {
					got := w.Match(tc.path, tc.trimExt, true)

					if !sameIDs(perfIDs(got.Performers), want.performers) {
						t.Errorf("%s: performers: got %v, want %v", name, perfIDs(got.Performers), want.performers)
					}
					if studioID(got.Studio) != want.studio {
						t.Errorf("%s: studio: got %d, want %d", name, studioID(got.Studio), want.studio)
					}
					if !sameIDs(tagIDs(got.Tags), want.tags) {
						t.Errorf("%s: tags: got %v, want %v", name, tagIDs(got.Tags), want.tags)
					}

					// the studio is only matched when asked for
					if got := w.Match(tc.path, tc.trimExt, false); got.Studio != nil {
						t.Errorf("%s: studio was matched when not asked for", name)
					}
				}
			})
		}
	}
}

func TestBulkMatcherNoEntities(t *testing.T) {
	w := NewBulkMatcher(BulkEntities{}).NewWorker()

	got := w.Match(filepath.Join("lib", "foo bar", "001.mp4"), false, true)
	if len(got.Performers) != 0 || got.Studio != nil || len(got.Tags) != 0 {
		t.Errorf("expected no matches, got %v", got)
	}
}

// bulkReference works out what a path matches directly from the definition:
// an entity matches if the regular expression for one of its names is found
// in the path and, when candidates are found by prefix, one of its names
// begins with the same two characters as a word in the path or with a single
// letter word.
//
// More than one studio is returned if their names are found equally far
// along the path, in which case any of them is acceptable.
func bulkReference(e BulkEntities, path string, trimExt bool) (performers []int, studios []int, tags []int) {
	lowered := strings.ToLower(path)
	useUnicode := !allASCII(path)

	var prefixes []pathPrefix
	for _, w := range getPathWords(path, trimExt && e.CandidatesByPrefix) {
		prefix, _ := namePrefix(w)
		prefixes = append(prefixes, prefix)
	}

	isCandidate := func(names []string) bool {
		if !e.CandidatesByPrefix {
			return true
		}

		for _, name := range names {
			if prefix, ok := namePrefix(name); ok && slices.Contains(prefixes, prefix) {
				return true
			}
		}

		return hasSingleFirstChar(names[0], names[1:])
	}

	// the index of the last place that any of the names is found
	lastIndex := func(names []string) int {
		ret := -1
		for _, name := range names {
			ret = max(ret, regexpLastIndex(name, useUnicode, lowered))
		}
		return ret
	}

	for _, p := range e.Performers {
		names := []string{p.Name}
		if isCandidate(names) && lastIndex(names) != -1 {
			performers = append(performers, p.ID)
		}
	}

	best := -1
	for _, s := range e.Studios {
		names := append([]string{s.Studio.Name}, s.Aliases...)
		if !isCandidate(names) {
			continue
		}

		switch index := lastIndex(names); {
		case index == -1:
		case index > best:
			best = index
			studios = []int{s.Studio.ID}
		case index == best:
			studios = append(studios, s.Studio.ID)
		}
	}

	for _, tag := range e.Tags {
		names := append([]string{tag.Tag.Name}, tag.Aliases...)
		if isCandidate(names) && lastIndex(names) != -1 {
			tags = append(tags, tag.Tag.ID)
		}
	}

	return
}

// TestBulkMatcherRandom checks the matcher against bulkReference for random
// names and paths, which are made from a small vocabulary so that the names
// are often found, share prefixes, and include every awkward kind of name.
func TestBulkMatcherRandom(t *testing.T) {
	sep := string(filepath.Separator)

	words := []string{"aa", "ab", "abc", "ba", "b", "a", "ca", "É", "éa", "日本", "a+b", "+a", "x" + sep + "y", "a.b", "-a", "aa-"}
	nameJoins := []string{" ", " ", " ", "", "  ", "-"}

	pathWords := []string{"aa", "ab", "abc", "ba", "b", "a", "ca", "É", "éa", "日本", "a+b", "+a", "x", "y", "AB", "Aa", "c", "1", "aab"}
	pathJoins := []string{" ", " ", ".", "-", "_", "", "+", "(", sep, sep}

	rng := rand.New(rand.NewSource(3))

	randomName := func() string {
		var sb strings.Builder
		n := 1 + rng.Intn(3)
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteString(nameJoins[rng.Intn(len(nameJoins))])
			}
			sb.WriteString(words[rng.Intn(len(words))])
		}
		if rng.Intn(20) == 0 {
			return " " + sb.String()
		}
		if rng.Intn(4) == 0 {
			return strings.ToUpper(sb.String())
		}
		return sb.String()
	}

	randomNames := func(max int) []string {
		ret := []string{randomName()}
		n := rng.Intn(max + 1)
		for i := 0; i < n; i++ {
			ret = append(ret, randomName())
		}
		return ret
	}

	randomPathPart := func(maxWords int) string {
		var sb strings.Builder
		n := rng.Intn(maxWords + 1)
		for i := 0; i < n; i++ {
			if i > 0 {
				sb.WriteString(pathJoins[rng.Intn(len(pathJoins))])
			}
			sb.WriteString(pathWords[rng.Intn(len(pathWords))])
		}
		return sb.String()
	}

	const sets = 250
	const dirsPerSet = 12
	const filesPerDir = 6

	total, matched := 0, 0
	for i := 0; i < sets; i++ {
		var performers []string
		var studios, tags [][]string
		for j := rng.Intn(6); j >= 0; j-- {
			performers = append(performers, randomName())
		}
		for j := rng.Intn(6); j >= 0; j-- {
			studios = append(studios, randomNames(2))
		}
		for j := rng.Intn(6); j >= 0; j-- {
			tags = append(tags, randomNames(2))
		}

		entities := bulkTestEntities(performers, studios, tags)
		entities.CandidatesByPrefix = i%2 == 0

		w := NewBulkMatcher(entities).NewWorker()

		var paths []string
		for d := 0; d < dirsPerSet; d++ {
			dir := randomPathPart(5)
			for f := 0; f < filesPerDir; f++ {
				base := randomPathPart(3)
				switch rng.Intn(8) {
				case 0:
					// no directory
					paths = append(paths, base)
				case 1:
					paths = append(paths, dir+sep+base)
				default:
					paths = append(paths, dir+sep+base+"."+pathWords[rng.Intn(len(pathWords))])
				}
			}
		}

		// mostly in directory order, as they are when auto-tagging, but
		// sometimes not
		if i%4 < 2 {
			rng.Shuffle(len(paths), func(a, b int) { paths[a], paths[b] = paths[b], paths[a] })
		}

		for _, path := range paths {
			trimExt := rng.Intn(2) == 0

			wantPerformers, wantStudios, wantTags := bulkReference(entities, path, trimExt)
			got := w.Match(path, trimExt, true)

			describe := func() string {
				return fmt.Sprintf("path %q trimExt=%v byPrefix=%v\nperformers %q\nstudios %q\ntags %q", path, trimExt, entities.CandidatesByPrefix, performers, studios, tags)
			}

			if !sameIDs(perfIDs(got.Performers), wantPerformers) {
				t.Fatalf("performers: got %v, want %v\n%s", perfIDs(got.Performers), wantPerformers, describe())
			}
			if !sameIDs(tagIDs(got.Tags), wantTags) {
				t.Fatalf("tags: got %v, want %v\n%s", tagIDs(got.Tags), wantTags, describe())
			}
			if id := studioID(got.Studio); (id == 0) != (len(wantStudios) == 0) || (id != 0 && !slices.Contains(wantStudios, id)) {
				t.Fatalf("studio: got %d, want one of %v\n%s", id, wantStudios, describe())
			}

			total++
			if len(wantPerformers) > 0 || len(wantStudios) > 0 || len(wantTags) > 0 {
				matched++
			}
		}
	}

	// ensure that the test is exercising matches as well as misses
	if matched < total/5 || matched > total*19/20 {
		t.Fatalf("%d of %d random paths matched", matched, total)
	}
}
