package match

import (
	"path/filepath"
	"strings"

	"github.com/stashapp/stash/pkg/models"
)

// BulkStudio is a studio to match, with its aliases.
type BulkStudio struct {
	Studio  *models.Studio
	Aliases []string
}

// BulkTag is a tag to match, with its aliases.
type BulkTag struct {
	Tag     *models.Tag
	Aliases []string
}

// BulkEntities holds the performers, studios and tags that a BulkMatcher
// matches paths against.
type BulkEntities struct {
	Performers []*models.Performer
	Studios    []BulkStudio
	Tags       []BulkTag

	// CandidatesByPrefix limits the entities that are matched against a path
	// to its candidates, as PathToPerformers, PathToStudio and PathToTags do.
	// These are the entities with a name or alias that begins with the same
	// two characters as a word in the path, or with a single letter word.
	// The extension of the path is not used for this if trimExt is set.
	//
	// Otherwise, every entity is matched against every path.
	//
	// The difference is only seen for a name that doesn't begin with two
	// letters or digits, such as "X" or "(foo)". On its own, a name like
	// that is never a candidate.
	CandidatesByPrefix bool
}

// BulkMatcher matches paths against a set of performers, studios and tags.
// It is intended for matching a large number of paths, as the auto-tag task
// does. With BulkEntities.CandidatesByPrefix, it gives the results of
// PathToPerformers, PathToStudio and PathToTags.
//
// A path matches a performer or tag if their name is found in it, and
// matches the studio whose name is found furthest along it. A name is found
// in a path as described for nameMatcher. For studios and tags, their aliases
// are names too.
//
// Files in a library mostly share their directory with many other files, so
// matching whole paths repeats the same work for the directory part of each.
// A BulkWorker matches the directory once, then only the base name of each
// path in it. This relies on two properties that nearly all names have:
//
//   - the name can't match across the path separator, so it is in a path if
//     and only if it is in the directory or in the base name
//   - the name begins with two word characters, so it can only be in a part
//     of the path that has a word beginning with them: that is, a part that
//     it is a candidate for
//
// An entity with a name or alias where either isn't true is matched against
// the whole of each path that it is a candidate for instead. See
// bulkEntity.fullPath.
//
// A BulkMatcher is safe for concurrent use. Each goroutine that matches paths
// needs its own BulkWorker.
type BulkMatcher struct {
	performers *bulkKind
	studios    *bulkKind
	tags       *bulkKind

	performerModels []*models.Performer
	studioModels    []*models.Studio
	tagModels       []*models.Tag

	candidatesByPrefix bool
}

// bulkName is a name or alias to match.
type bulkName struct {
	// ascii is used for paths that are plain ASCII, and unicode for those
	// that are not, as pathMatcher does
	ascii   *nameMatcher
	unicode *nameMatcher
}

func newBulkName(name string) bulkName {
	return bulkName{
		ascii:   newNameMatcher(name, false),
		unicode: newNameMatcher(name, true),
	}
}

func (n *bulkName) matcher(useUnicode bool) *nameMatcher {
	if useUnicode {
		return n.unicode
	}
	return n.ascii
}

// bulkEntity is a performer, studio or tag to match.
type bulkEntity struct {
	// names holds the name, followed by any aliases that are matched
	names []bulkName

	// fullPath is true if the names must be matched against whole paths,
	// rather than against the directory and base name separately. This is
	// the case if any of the names:
	//   - contains the path separator, so could match across the two
	//   - doesn't begin with two word characters, so could be in a part of
	//     the path that the entity is not a candidate for
	//   - is matched using a regular expression
	fullPath bool
}

// matches returns true if any of the names are found in the lowercased text.
func (e *bulkEntity) matches(lowered string, useUnicode bool) bool {
	for i := range e.names {
		if e.names[i].matcher(useUnicode).matches(lowered) {
			return true
		}
	}

	return false
}

// bulkKind holds the performers, the studios or the tags to match. The
// entities are those of the BulkEntities, in the same order, and are referred
// to by their index.
type bulkKind struct {
	entities []bulkEntity

	// byPrefix and always hold the entities that are candidates for a path:
	// those with a name beginning with the same two characters as a word in
	// the path, and those which are candidates for every path.
	//
	// The entities in always have a name that doesn't begin with two word
	// characters, so all of them have fullPath set. With candidatesByPrefix,
	// they are only those with a name that begins with a single letter
	// followed by a separator: the others are left out, and are only matched
	// where they are candidates by another of their names. Otherwise they
	// are all of the entities with such a name, which makes the candidates
	// for a path all of the entities that could be found in it.
	byPrefix map[pathPrefix][]int32
	always   []int32

	candidatesByPrefix bool
}

func newBulkKind(n int, candidatesByPrefix bool) *bulkKind {
	return &bulkKind{
		entities:           make([]bulkEntity, 0, n),
		byPrefix:           make(map[pathPrefix][]int32),
		candidatesByPrefix: candidatesByPrefix,
	}
}

func (k *bulkKind) add(name string, aliases []string) {
	idx := int32(len(k.entities))

	e := bulkEntity{
		names: make([]bulkName, 0, 1+len(aliases)),
	}

	// always is true if the entity is a candidate for every path
	always := false

	addName := func(name string) {
		n := newBulkName(name)
		e.names = append(e.names, n)

		if n.ascii.re != nil || strings.ContainsRune(strings.ToLower(name), filepath.Separator) {
			e.fullPath = true
		}

		prefix, ok := namePrefix(name)
		if !ok || !isWordRune(prefix[0]) || !isWordRune(prefix[1]) {
			// no word in a path begins with this prefix
			e.fullPath = true
			always = always || !k.candidatesByPrefix
		}

		if !ok {
			return
		}

		// entities are added in order, so if this one is already in the
		// bucket, it is the last one in it
		bucket := k.byPrefix[prefix]
		if len(bucket) == 0 || bucket[len(bucket)-1] != idx {
			k.byPrefix[prefix] = append(bucket, idx)
		}
	}

	addName(name)
	for _, a := range aliases {
		addName(a)
	}

	if always || hasSingleFirstChar(name, aliases) {
		// see bulkKind.always
		e.fullPath = true
		k.always = append(k.always, idx)
	}

	k.entities = append(k.entities, e)
}

// NewBulkMatcher returns a BulkMatcher for the entities.
func NewBulkMatcher(entities BulkEntities) *BulkMatcher {
	ret := &BulkMatcher{
		candidatesByPrefix: entities.CandidatesByPrefix,
	}

	if len(entities.Performers) > 0 {
		ret.performers = newBulkKind(len(entities.Performers), entities.CandidatesByPrefix)
		ret.performerModels = entities.Performers
		for _, p := range entities.Performers {
			// performer aliases are not matched. See PathToPerformers.
			ret.performers.add(p.Name, nil)
		}
	}

	if len(entities.Studios) > 0 {
		ret.studios = newBulkKind(len(entities.Studios), entities.CandidatesByPrefix)
		ret.studioModels = make([]*models.Studio, len(entities.Studios))
		for i, s := range entities.Studios {
			ret.studioModels[i] = s.Studio
			ret.studios.add(s.Studio.Name, s.Aliases)
		}
	}

	if len(entities.Tags) > 0 {
		ret.tags = newBulkKind(len(entities.Tags), entities.CandidatesByPrefix)
		ret.tagModels = make([]*models.Tag, len(entities.Tags))
		for i, t := range entities.Tags {
			ret.tagModels[i] = t.Tag
			ret.tags.add(t.Tag.Name, t.Aliases)
		}
	}

	return ret
}

// BulkMatch holds the performers, studio and tags that match a path.
type BulkMatch struct {
	Performers []*models.Performer
	Studio     *models.Studio
	Tags       []*models.Tag
}

// BulkWorker matches paths using a BulkMatcher. It is not safe for concurrent
// use.
//
// It keeps what it worked out for the directory of the last path it matched,
// so it is most effective when paths in the same directory are matched one
// after another.
type BulkWorker struct {
	m *BulkMatcher

	performers bulkWorkerKind
	studios    bulkWorkerKind
	tags       bulkWorkerKind

	// the directory of the last path
	dirSet     bool
	hasDir     bool
	dir        string
	dirLower   string
	dirUnicode bool

	// the current path
	baseLower   string
	baseUnicode bool
	full        string
	fullBuilt   bool

	// basePrefixes holds the prefixes of the words in the base name of the
	// current path, which make the entities candidates for it. If the
	// extension is trimmed for that, extPrefixes holds the further prefixes
	// of the words in the extension.
	basePrefixes []pathPrefix
	extPrefixes  []pathPrefix

	// scratch space
	dirPrefixes []pathPrefix
	hits        []bulkHit
}

// bulkHit is an entity that matches the current path.
type bulkHit struct {
	// rank is the position of the entity among the candidates for the path
	rank   int32
	entity int32
}

// bulkWorkerKind is the state of a BulkWorker for one kind of entity.
type bulkWorkerKind struct {
	kind *bulkKind

	// dirMark and fileMark record, for each entity, the directory and the
	// path that it was last a candidate for, as the values that dirGen and
	// fileGen had at the time. This marks the candidates without having to
	// clear the marks for each new directory and path.
	dirMark  []uint32
	fileMark []uint32
	dirGen   uint32
	fileGen  uint32

	// dirPos is the index in dirCands of each entity that is a candidate
	// for the directory
	dirPos []int32

	// dirCands holds the candidates for the directory, in order
	dirCands []int32
	// dirMatched holds whether each of dirCands is found in the directory
	dirMatched []bool
	// dirHot holds whether each of dirCands needs to be considered for
	// every path in the directory, rather than only for those that it is
	// also a candidate for by their base name. These are the ones that are
	// found in the directory, and the ones matched against the whole path.
	dirHot []bool
	// dirHotPos holds the indexes in dirCands for which dirHot is set
	dirHotPos []int32
}

func newBulkWorkerKind(kind *bulkKind) bulkWorkerKind {
	if kind == nil {
		return bulkWorkerKind{}
	}

	n := len(kind.entities)
	return bulkWorkerKind{
		kind:     kind,
		dirMark:  make([]uint32, n),
		fileMark: make([]uint32, n),
		dirPos:   make([]int32, n),
	}
}

// NewWorker returns a BulkWorker for the matcher.
func (m *BulkMatcher) NewWorker() *BulkWorker {
	return &BulkWorker{
		m:          m,
		performers: newBulkWorkerKind(m.performers),
		studios:    newBulkWorkerKind(m.studios),
		tags:       newBulkWorkerKind(m.tags),
	}
}

// nextGen advances a generation counter. The marks are cleared if it wraps,
// so that an old mark can't be mistaken for a current one.
func nextGen(gen *uint32, marks []uint32) {
	*gen++
	if *gen == 0 {
		clear(marks)
		*gen = 1
	}
}

// setDir works out the candidates for a directory, and which of them are
// found in it.
func (k *bulkWorkerKind) setDir(prefixes []pathPrefix, hasDir bool, dirLower string, dirUnicode bool) {
	if k.kind == nil {
		return
	}

	nextGen(&k.dirGen, k.dirMark)

	k.dirCands = k.dirCands[:0]
	k.dirMatched = k.dirMatched[:0]
	k.dirHot = k.dirHot[:0]
	k.dirHotPos = k.dirHotPos[:0]

	if !hasDir {
		return
	}

	for _, prefix := range prefixes {
		for _, e := range k.kind.byPrefix[prefix] {
			if k.dirMark[e] == k.dirGen {
				continue
			}

			pos := int32(len(k.dirCands))
			k.dirMark[e] = k.dirGen
			k.dirPos[e] = pos

			entity := &k.kind.entities[e]
			matched := !entity.fullPath && entity.matches(dirLower, dirUnicode)
			hot := matched || entity.fullPath

			k.dirCands = append(k.dirCands, e)
			k.dirMatched = append(k.dirMatched, matched)
			k.dirHot = append(k.dirHot, hot)
			if hot {
				k.dirHotPos = append(k.dirHotPos, pos)
			}
		}
	}
}

func (w *BulkWorker) setDir(dir string, hasDir bool) {
	w.dirSet = true
	w.hasDir = hasDir
	w.dir = dir
	w.dirLower = ""
	w.dirUnicode = false
	w.dirPrefixes = w.dirPrefixes[:0]

	if hasDir {
		w.dirLower = strings.ToLower(dir)
		w.dirUnicode = !allASCII(dir)
		// the extension is only ever trimmed from the base name
		w.dirPrefixes = appendPathPrefixes(w.dirPrefixes, dir, false)
	}

	w.performers.setDir(w.dirPrefixes, hasDir, w.dirLower, w.dirUnicode)
	w.studios.setDir(w.dirPrefixes, hasDir, w.dirLower, w.dirUnicode)
	w.tags.setDir(w.dirPrefixes, hasDir, w.dirLower, w.dirUnicode)
}

// fullLower returns the whole of the current path, lowercased.
func (w *BulkWorker) fullLower() string {
	if !w.fullBuilt {
		w.fullBuilt = true
		if w.hasDir {
			w.full = w.dirLower + string(filepath.Separator) + w.baseLower
		} else {
			w.full = w.baseLower
		}
	}

	return w.full
}

// fullUnicode returns whether the current path has non-ASCII characters.
func (w *BulkWorker) fullUnicode() bool {
	return w.dirUnicode || w.baseUnicode
}

// matchKind returns the entities that match the current path, in the order
// that they are candidates for it. The result is only valid until the next
// call.
func (w *BulkWorker) matchKind(k *bulkWorkerKind) []bulkHit {
	hits := w.hits[:0]

	nextGen(&k.fileGen, k.fileMark)

	// matchFull returns whether an entity that has to be matched against the
	// whole path is found in it
	matchFull := func(entity *bulkEntity) bool {
		return entity.matches(w.fullLower(), w.fullUnicode())
	}

	// the candidates for the directory that are, or may be, found in every
	// path in it
	for _, pos := range k.dirHotPos {
		e := k.dirCands[pos]
		entity := &k.kind.entities[e]

		// otherwise, it is found in the directory
		if !entity.fullPath || matchFull(entity) {
			hits = append(hits, bulkHit{rank: pos, entity: e})
		}
	}

	// candidates for the whole path are those for the directory, followed by
	// those for the base name, followed by those for every path
	rank := int32(len(k.dirCands))

	for _, prefix := range w.basePrefixes {
		for _, e := range k.kind.byPrefix[prefix] {
			if k.fileMark[e] == k.fileGen {
				continue
			}
			k.fileMark[e] = k.fileGen

			entity := &k.kind.entities[e]

			if k.dirMark[e] == k.dirGen {
				// also a candidate for the directory
				pos := k.dirPos[e]
				if k.dirHot[pos] {
					// handled above
					continue
				}

				// it isn't in the directory
				if entity.matches(w.baseLower, w.baseUnicode) {
					hits = append(hits, bulkHit{rank: pos, entity: e})
				}

				continue
			}

			// it isn't a candidate for the directory, so it isn't in it
			var matched bool
			if entity.fullPath {
				matched = matchFull(entity)
			} else {
				matched = entity.matches(w.baseLower, w.baseUnicode)
			}

			if matched {
				hits = append(hits, bulkHit{rank: rank, entity: e})
			}
			rank++
		}
	}

	// a candidate for the directory that isn't found in it may be found in
	// the extension, which it wasn't considered for above if the extension
	// was trimmed
	for _, prefix := range w.extPrefixes {
		for _, e := range k.kind.byPrefix[prefix] {
			if k.dirMark[e] != k.dirGen || k.fileMark[e] == k.fileGen {
				continue
			}
			k.fileMark[e] = k.fileGen

			pos := k.dirPos[e]
			if k.dirHot[pos] {
				continue
			}

			if k.kind.entities[e].matches(w.baseLower, w.baseUnicode) {
				hits = append(hits, bulkHit{rank: pos, entity: e})
			}
		}
	}

	for _, e := range k.kind.always {
		if k.dirMark[e] == k.dirGen || k.fileMark[e] == k.fileGen {
			// handled above
			continue
		}

		if matchFull(&k.kind.entities[e]) {
			hits = append(hits, bulkHit{rank: rank, entity: e})
		}
		rank++
	}

	// order by rank. There are few hits, and they are mostly in order.
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].rank < hits[j-1].rank; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}

	w.hits = hits
	return hits
}

// Match returns the performers, studio and tags that match the path. The
// studio is not matched unless matchStudio is true.
//
// If trimExt is true, the extension of the path is not used to find its
// candidates. See BulkEntities.CandidatesByPrefix.
func (w *BulkWorker) Match(path string, trimExt bool, matchStudio bool) BulkMatch {
	// every entity that could be found in the path must be a candidate
	trimExt = trimExt && w.m.candidatesByPrefix

	var (
		dir    string
		base   = path
		hasDir bool
	)

	if i := strings.LastIndexByte(path, filepath.Separator); i != -1 {
		dir = path[:i]
		base = path[i+1:]
		hasDir = true
	}

	if !w.dirSet || hasDir != w.hasDir || dir != w.dir {
		w.setDir(dir, hasDir)
	}

	w.baseLower = strings.ToLower(base)
	w.baseUnicode = !allASCII(base)
	w.full = ""
	w.fullBuilt = false
	w.basePrefixes = appendPathPrefixes(w.basePrefixes[:0], base, trimExt)
	w.extPrefixes = nil

	if trimExt {
		if ext := filepath.Ext(base); ext != "" {
			n := len(w.basePrefixes)
			all := appendPathPrefixes(w.basePrefixes, ext, false)
			w.basePrefixes = all[:n]
			w.extPrefixes = all[n:]
		}
	}

	var ret BulkMatch

	if w.performers.kind != nil {
		for _, hit := range w.matchKind(&w.performers) {
			ret.Performers = append(ret.Performers, w.m.performerModels[hit.entity])
		}
	}

	if matchStudio && w.studios.kind != nil {
		// of the studios that match, the one with the name or alias that is
		// found furthest along the path is used. The first is used if they
		// are found at the same place.
		index := -1
		for _, hit := range w.matchKind(&w.studios) {
			entity := &w.studios.kind.entities[hit.entity]
			for i := range entity.names {
				matchIndex := entity.names[i].matcher(w.fullUnicode()).lastIndex(w.fullLower())
				if matchIndex != -1 && matchIndex > index {
					ret.Studio = w.m.studioModels[hit.entity]
					index = matchIndex
				}
			}
		}
	}

	if w.tags.kind != nil {
		for _, hit := range w.matchKind(&w.tags) {
			ret.Tags = append(ret.Tags, w.m.tagModels[hit.entity])
		}
	}

	return ret
}
