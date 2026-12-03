package match

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stashapp/stash/pkg/sliceutil"
)

// nameMatcher finds a performer, studio or tag name in lowercased paths. It
// gives exactly the results of the regular expression built by nameToRegexp,
// without running a regular expression: matching every candidate name
// against every path is where an auto-tag run spends its time, and the
// general-purpose regexp engine is an order of magnitude slower at it than
// searching for the name directly.
//
// The expression for a name is, in order:
//
//   - a start boundary: the start of the text, or a single character that
//     isn't part of a word
//   - the lowercased name, where each space matches any number of the
//     separator characters .-_ and space
//   - an end boundary: the end of the text, or a single character that isn't
//     part of a word
//
// A word is made of ASCII letters and digits, and also any other letter if
// the path isn't plain ASCII. Note that underscore is a boundary.
type nameMatcher struct {
	// segments holds the lowercased name, split at each space. None are
	// empty.
	segments []string

	// useUnicode is true if non-ASCII letters are part of words
	useUnicode bool

	// re is set if the name has a form that isn't handled here: one that is
	// empty, or that has leading, trailing or consecutive spaces. These are
	// matched using the regular expression itself.
	re *regexp.Regexp
}

func newNameMatcher(name string, useUnicode bool) *nameMatcher {
	// nameToRegexp lowercases the name after escaping it. Escaping only adds
	// backslashes in front of ASCII punctuation, so the text that the
	// expression matches is the lowercased name.
	segments := strings.Split(strings.ToLower(name), " ")

	for _, s := range segments {
		if s == "" {
			return &nameMatcher{
				useUnicode: useUnicode,
				re:         nameToRegexp(name, useUnicode),
			}
		}
	}

	return &nameMatcher{
		segments:   segments,
		useUnicode: useUnicode,
	}
}

// isNameSeparator returns true for the characters that a space in a name
// matches any number of.
func isNameSeparator(c byte) bool {
	return c == '.' || c == '-' || c == '_' || c == ' '
}

// isBoundary returns true if r can be the single character on either side of
// a name: an underscore, or anything that isn't part of a word.
func (m *nameMatcher) isBoundary(r rune) bool {
	if r < utf8.RuneSelf {
		return !('0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z')
	}

	return !m.useUnicode || !unicode.IsLetter(r)
}

// matchFrom matches the segments from index i onwards, followed by the end
// boundary, against s at pos. The segment before i has just been matched,
// ending at pos. It returns the end of the match, or -1.
//
// Alternatives are tried in the order that the regular expression tries them,
// so that the match that is found has the same end.
func (m *nameMatcher) matchFrom(s string, pos int, i int) int {
	if i == len(m.segments) {
		// the end of the text is tried before a boundary character
		if pos == len(s) {
			return pos
		}

		r, width := utf8.DecodeRuneInString(s[pos:])
		if m.isBoundary(r) {
			return pos + width
		}

		return -1
	}

	// as many separators as possible are matched first
	n := 0
	for pos+n < len(s) && isNameSeparator(s[pos+n]) {
		n++
	}

	segment := m.segments[i]

	if !isNameSeparator(segment[0]) {
		// the segment can only follow all of the separators: after any
		// fewer, the next character is a separator
		if !strings.HasPrefix(s[pos+n:], segment) {
			return -1
		}

		return m.matchFrom(s, pos+n+len(segment), i+1)
	}

	// the segment begins with a separator character itself, so it may begin
	// within the run of separators
	for k := n; k >= 0; k-- {
		if !strings.HasPrefix(s[pos+k:], segment) {
			continue
		}

		if end := m.matchFrom(s, pos+k+len(segment), i+1); end != -1 {
			return end
		}
	}

	return -1
}

// next returns the bounds of the leftmost match in s that starts at or after
// pos. A match starts at its start boundary character, if it has one.
func (m *nameMatcher) next(s string, pos int) (start int, end int, found bool) {
	first := m.segments[0]

	// find each place that the name could begin. These are in order of where
	// the match would start.
	for from := 0; from <= len(s); {
		i := strings.Index(s[from:], first)
		if i == -1 {
			break
		}

		nameStart := from + i
		from = nameStart + 1

		// the start boundary. The start of the text is tried before a
		// boundary character.
		start = 0
		if nameStart > 0 {
			r, width := utf8.DecodeLastRuneInString(s[:nameStart])
			if !m.isBoundary(r) {
				continue
			}

			start = nameStart - width
		}

		if start < pos {
			continue
		}

		if end := m.matchFrom(s, nameStart+len(first), 1); end != -1 {
			return start, end, true
		}
	}

	return 0, 0, false
}

// matches returns true if the name is found in the lowercased path.
func (m *nameMatcher) matches(loweredPath string) bool {
	if m.re != nil {
		return m.re.MatchString(loweredPath)
	}

	_, _, found := m.next(loweredPath, 0)
	return found
}

// lastIndex returns the index in the lowercased path of the right-most match
// of the name, or -1 if it is not found. As with the regular expression,
// matches are found from the left and do not overlap, which means that a
// boundary character between two names is only part of the first.
func (m *nameMatcher) lastIndex(loweredPath string) int {
	if m.re != nil {
		found := m.re.FindAllStringIndex(loweredPath, -1)
		if found == nil {
			return -1
		}
		return found[len(found)-1][0]
	}

	ret := -1
	pos := 0
	for {
		start, end, found := m.next(loweredPath, pos)
		if !found {
			return ret
		}

		ret = start
		// matches are never empty
		pos = end
	}
}

// pathPrefix is the first two characters of a word in a path or a name,
// lowercased. Names are indexed by it to find the ones that could be in a
// path.
type pathPrefix [2]rune

// isWordRune returns true if r is part of a word in a path, as opposed to
// something that separates words. See separatorPattern.
func isWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	}

	// an invalid byte decodes as utf8.RuneError, which isn't a letter
	return unicode.IsLetter(r)
}

// appendPathPrefixes appends the prefix of each word in the path that has
// more than one character, in order, leaving out those that dst already has.
// It gives the lowercased results of getPathWords.
func appendPathPrefixes(dst []pathPrefix, path string, trimExt bool) []pathPrefix {
	if trimExt {
		// as getPathWords does
		path = strings.TrimSuffix(path, filepath.Ext(path))
	}

	// the number of characters seen in the current word
	n := 0
	var prefix pathPrefix

	for _, r := range path {
		if !isWordRune(r) {
			n = 0
			continue
		}

		if n < 2 {
			prefix[n] = unicode.ToLower(r)
		}
		n++

		if n == 2 {
			dst = sliceutil.AppendUnique(dst, prefix)
		}
	}

	return dst
}

// namePrefix returns the prefix that a name is indexed by. It returns false
// if the name has fewer than two characters.
func namePrefix(name string) (pathPrefix, bool) {
	var ret pathPrefix

	n := 0
	for _, r := range name {
		ret[n] = unicode.ToLower(r)
		n++
		if n == 2 {
			return ret, true
		}
	}

	return ret, false
}
