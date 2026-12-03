package match

import (
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stashapp/stash/pkg/sliceutil"
)

// regexpLastIndex is the behaviour that nameMatcher must reproduce: the
// lowercased path is matched against the regular expression for the name.
func regexpLastIndex(name string, useUnicode bool, loweredPath string) int {
	found := nameToRegexp(name, useUnicode).FindAllStringIndex(loweredPath, -1)
	if found == nil {
		return -1
	}
	return found[len(found)-1][0]
}

func assertNameMatcher(t *testing.T, name string, path string) {
	t.Helper()

	// as newPathMatcher does
	useUnicode := !allASCII(path)
	lowered := strings.ToLower(path)

	m := newNameMatcher(name, useUnicode)

	want := regexpLastIndex(name, useUnicode, lowered)
	if got := m.lastIndex(lowered); got != want {
		t.Fatalf("lastIndex: name %q path %q (unicode=%v): got %d, want %d", name, path, useUnicode, got, want)
	}

	if got := m.matches(lowered); got != (want != -1) {
		t.Fatalf("matches: name %q path %q (unicode=%v): got %v, want %v", name, path, useUnicode, got, want != -1)
	}
}

func TestNameMatcher(t *testing.T) {
	tests := []struct {
		name string
		path string
		// want is the index in the lowercased path of the last place that
		// the name is found, or -1
		want int
	}{
		// from the package documentation of autotag
		{"foo bar", "foo bar.mp4", 0},
		{"foo bar", "foobar.mp4", 0},
		{"foo bar", "foo.bar.mp4", 0},
		{"foo bar", "foo-bar.mp4", 0},
		{"foo bar", "aaa.foo bar.bbb.mp4", 3},
		{"foo bar", "aafoo bar.mp4", -1},
		{"foo bar", "foo barbb.mp4", -1},
		{"foo bar", "foo/bar.mp4", -1},

		// boundaries
		{"foo", "foo", 0},
		{"foo", "/foo", 0},
		{"foo", "foo/", 0},
		{"foo", "_foo_", 0},
		{"foo", "1foo", -1},
		{"foo", "foo1", -1},
		{"foo", "xfoo", -1},
		{"foo", "foox", -1},
		{"foo", "FOO", 0},
		{"Foo", "foo", 0},

		// a boundary character is only part of one match
		{"foo", "foo/foo", 0},
		{"foo", "foo//foo", 4},
		{"foo", "foo_foo_foo", 7},
		{"foo", "/foo/foo/foo/", 8},
		{"aa", "aa aa aa", 5},
		{"a a", "a a a a", 0},
		{"a a", "aaaa aa a.a", 4},

		// the name begins after the first character
		{"foo", " foo", 0},
		{"oo", "foo oo", 3},

		// separators between the words of a name
		{"foo bar", "foo._- bar", 0},
		{"foo bar", "foo/._bar", -1},
		{"foo bar baz", "foo.bar-baz", 0},
		{"foo bar baz", "foobarbaz", 0},
		{"foo bar baz", "foo bar ba", -1},

		// names with separator and special characters
		{"foo -bar", "foo---bar", 0},
		{"foo -bar", "foo bar", -1},
		{"foo .bar", "foo...bar.", 0},
		{"foo _", "foo___", 0},
		// the separators before a word that begins with one are matched
		// greedily, which decides where the following match can begin
		{"a -", "a---a -", 0},
		{"a -", "a--a -", 0},
		{"a .b", "a...b.a .b", 0},
		{"a - -", "a-----a - -", 0},
		{"foo _", "foo", -1},
		{"a.b", "a.b", 0},
		{"a.b", "axb", -1},
		{"a+b (c)", "a+b (c)", 0},
		{"a+b (c)", "/a+b.(c)/", 0},
		{"[x]", "[x]", 0},
		{"a\\b", "c:\\a\\b\\c", 2},
		{"a/b", "x/a/b/y", 1},
		{"-", "a - b", 1},
		{"_", "a_b", -1},

		// names that are matched using the regular expression
		{"", "foo", -1},
		{"", "", 0},
		{" ", "foo bar", -1},
		{" foo", "a foo", 1},
		{"foo ", "foo b", 0},
		{"foo  bar", "foo bar", 0},
		{"foo  bar", "foobar", 0},

		// unicode
		{"josé", "/José/1.jpg", 0},
		{"josé", "/xjosé/1.jpg", -1},
		{"jose", "/éjose/1.jpg", -1},
		{"jose", "/jose—x/é.jpg", 0},
		{"jose", "/日本jose/1.jpg", -1},
		{"jose", "/日本 jose。/1.jpg", 7},
		{"日本", "日本", 0},
		{"日本", "x日本", -1},
		{"日本", "/日本/日本/", 0},
		{"ÀB c", "/àb.C/", 0},
		{"k", "K", 0},
		{"foo", "foo\xff", 0},
		{"foo", "\xfffoo", 0},
		{"foo\xff", "foo\xff", 0},
		{"é", "é", -1},
	}

	for _, tt := range tests {
		lowered := strings.ToLower(tt.path)
		m := newNameMatcher(tt.name, !allASCII(tt.path))

		if got := m.lastIndex(lowered); got != tt.want {
			t.Errorf("lastIndex: name %q path %q: got %d, want %d", tt.name, tt.path, got, tt.want)
		}

		if got := m.matches(lowered); got != (tt.want != -1) {
			t.Errorf("matches: name %q path %q: got %v, want %v", tt.name, tt.path, got, tt.want != -1)
		}

		// the regular expression that defines the matching must agree
		assertNameMatcher(t, tt.name, tt.path)
	}
}

// randomString builds a string from the alphabet, which is chosen so that
// names are frequently found, with all kinds of boundaries around them.
func randomString(rng *rand.Rand, alphabet []string, maxLen int) string {
	var sb strings.Builder
	n := rng.Intn(maxLen + 1)
	for i := 0; i < n; i++ {
		sb.WriteString(alphabet[rng.Intn(len(alphabet))])
	}
	return sb.String()
}

func TestNameMatcherRandom(t *testing.T) {
	nameAlphabets := [][]string{
		{"a", "b", " "},
		{"a", " ", "-"},
		{"a", "b", "A", " ", ".", "-", "_"},
		{"a", "b", "1", " ", " ", ".", "-", "_", "+", "(", ")", "/", "\\", "*", "?", "é", "日", "É"},
	}
	pathAlphabets := [][]string{
		{"a", "b", " "},
		{"a", "-", " "},
		{"a", "-", "-", " "},
		{"a", "b", "A", "B", " ", ".", "-", "_", "/"},
		{"a", "b", "A", "1", " ", ".", "-", "_", "/", "+", "(", ")", "\\", "*", "?", "\n"},
		{"a", "b", "A", "1", " ", ".", "-", "_", "/", "é", "É", "日", "—", "\u212a", "\xff", "٣"},
	}

	rng := rand.New(rand.NewSource(1))

	const iterations = 100000
	matched := 0
	for i := 0; i < iterations; i++ {
		name := randomString(rng, nameAlphabets[rng.Intn(len(nameAlphabets))], 5)
		path := randomString(rng, pathAlphabets[rng.Intn(len(pathAlphabets))], 14)

		if !utf8.ValidString(name) {
			// can't be compiled to a regular expression
			continue
		}

		assertNameMatcher(t, name, path)

		if regexpLastIndex(name, !allASCII(path), strings.ToLower(path)) != -1 {
			matched++
		}
	}

	// ensure that the test is exercising matches as well as misses
	if matched < iterations/20 {
		t.Fatalf("only %d of %d random cases matched", matched, iterations)
	}
}

func TestAppendPathPrefixes(t *testing.T) {
	alphabet := []string{"a", "b", "A", "É", "é", "1", " ", ".", "-", "_", "/", "日", "—", "\xff", "٣", "x"}
	rng := rand.New(rand.NewSource(2))

	check := func(path string, trimExt bool) {
		t.Helper()

		// getPathWords returns the prefixes with their original case, which
		// are then lowercased to look them up
		var want []pathPrefix
		for _, w := range getPathWords(path, trimExt) {
			prefix, ok := namePrefix(strings.ToLower(w))
			if !ok {
				t.Fatalf("path %q: word %q is too short", path, w)
			}
			want = sliceutil.AppendUnique(want, prefix)
		}

		got := appendPathPrefixes(nil, path, trimExt)

		if len(got) != len(want) {
			t.Fatalf("path %q trimExt=%v: got %v, want %v", path, trimExt, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("path %q trimExt=%v: got %v, want %v", path, trimExt, got, want)
			}
		}
	}

	for _, path := range []string{"", "a", "ab", "/foo/Bar baz/x_y.mp4", "foo.bar/baz", "no ext/", ".hidden", "Éa/éA"} {
		check(path, false)
		check(path, true)
	}

	for i := 0; i < 100000; i++ {
		path := randomString(rng, alphabet, 16)
		check(path, false)
		check(path, true)
	}
}

func TestNamePrefix(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"", ""},
		{"a", ""},
		{"ab", "ab"},
		{"AB", "ab"},
		{"Abc def", "ab"},
		{"Éa", "éa"},
		{"日本語", "日本"},
		{"a b", "a "},
		{"(x)", "(x"},
	} {
		prefix, ok := namePrefix(tc.name)

		got := ""
		if ok {
			got = string(prefix[:])
		}

		if got != tc.want {
			t.Errorf("name %q: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
