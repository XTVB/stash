# Auto-tag performance work

Speeds up the file-based (wildcard) auto-tag job by 20–30× on large
libraries without changing its matching semantics. On a library of
72,269 images and 578 performers (performers-only, idempotent re-run)
wall time drops from ~69s to ~2.4s.

> The pipeline described under "What changed" has since been replaced by a
> bulk one that builds on it. See "Bulk pipeline" at the end for what the
> code does now: the sections before it are the history of the first round.

## What changed

1. **Goroutine-safe `match.Cache`.** The existing single-letter caches
   now use `sync.Once`; a new regex cache memoises compiled name
   regexps so repeated autotag calls across many files don't pay the
   compile cost each time. The regex cache is a job-scoped `sync.Map`
   rather than the LRU used in `pkg/sqlite/regex.go`: nothing needs
   evicting within a job, and the LRU's single lock became contended
   once every worker hit it.

2. **Keyset pagination + removed fake concurrency.** The three
   `processScenes/Images/Galleries` loops switched from
   `LIMIT/OFFSET` to `WHERE id > lastID ORDER BY id ASC` (mirroring
   what `PathToScenesFn` already does). The prior
   `go tt.Start(&wg); wg.Wait()` pattern was pure scheduler overhead
   with zero parallelism — now a direct synchronous call.

3. **Per-match write transactions.** `autotag.{Scene,Image,Gallery}{Performers,Studios,Tags}AtPath`
   are now methods on `*Tagger` and wrap each per-match write in
   `txn.WithTxn`. The caller (`autoTagXxxTask.Start`) uses `WithDB`
   instead of `WithTxn`, so the write connection is only held when a
   match is actually applied — most files have none on a re-run.

4. **Parallel worker pool.** `processScenes/Images/Galleries` feed each
   file into a `job.TaskQueue` with its own slot channel, so autotag
   doesn't compete for upstream's shared generate slots. Reads fan out
   across `maxReadConnections=10`; writes still serialize on
   `maxWriteConnections=1` but only fire on matches. Worker count is
   twice the existing `parallel_tasks` config
   (`GetParallelTasksWithAutoDetection`, same knob as scan/generate;
   `0` = auto-detect, which yields `(NumCPU / 4) + 1`). Autotag is
   mostly read-bound and rarely writes, so it can use more workers
   than scan/generate.

5. **Preloaded entity sets + 2-rune prefix index.** At the start of
   `autoTagFiles` the enabled entity types are loaded once into the
   cache (with their aliases for studios/tags) and indexed by the
   first two lowercased runes of each name/alias. `PathToPerformers/Studio/Tags`
   use the prefix index when the cache is populated — same
   selectivity as the SQL `LIKE 'xx%'` prefilter, without the
   per-file DB roundtrip. The reader-based fallback is preserved
   because the built-in scraper (`pkg/scraper/autotag.go`) runs per
   request on a single scene and would be wasteful to preload for.

## Benchmarks

72,269 images / 578 performers, performers-only, idempotent re-run on
Apple Silicon:

| Variant | Wall | Speedup |
|---|---|---|
| Upstream baseline | 1m09.24s | 1.0× |
| Regex cache + keyset pagination + drop fake-goroutine | 59.67s | 1.16× |
| + per-match WithTxn + parallel workers (8) | 12.98s | 5.33× |
| + preload + 2-rune prefix index | **2.40s** | **28.9×** |

These were measured while developing the change, with 8 workers, before
the regex cache moved to `sync.Map` and the worker count doubled. To
re-measure, run `scripts/bench_autotag.sh`, which compares a build of
HEAD against HEAD~1.

(Intermediate experiments confirmed via `pprof`: pre-prefix-index the
top CPU cost was 33s cumulative in `PerformerStore.QueryForAutoTag`
across 8 workers. A naive in-memory matcher without the prefix
index regressed to 13.9s — regex-matching all 578 performers per
file beat the indexed `LIKE` prefilter. The prefix index restored
that selectivity without the DB roundtrip.)

## Tradeoffs

### Memory
- Preloaded performer/studio/tag slices hold one pointer per entity
  for the lifetime of the job (GC'd after). For 578 performers this
  is ~120KB. A library with 10k performers would use ~2MB.
- The prefix index is `map[string][]*Entity`. For 578 performers
  with ~30 distinct 2-rune prefixes, this is ~5KB.
- Studios/tags preload also copies their aliases. Alias strings for
  a few thousand entities are under 1MB.
- The regex cache compiles a `*regexp.Regexp` on first match. These
  are a few KB each and populated lazily. Worst case for a library
  that matches every preloaded entity against every file, a 10k
  performer library caps around 50MB of compiled regexps. Typical
  usage is well under 10MB. The cache is job-scoped so it's all
  freed when the job ends.

Practical upshot: memory footprint during auto-tag rises by tens of
MB on very large libraries. For a desktop-oriented media manager
this is comfortably below thresholds worth worrying about, and
nothing persists past the job.

### Concurrency
- The worker pool scales with the existing `parallel_tasks` config
  (2×), so users who tuned that setting for scan/generate already have
  their preference reflected here. `0` → auto-detect.
- `match.Cache` is safe for concurrent use: single-letter caches
  are `sync.Once`-guarded and the regex cache is a `sync.Map`; the
  prefix index is
  populated once at preload time before workers start, then read-
  only.
- `-race` is clean across both `pkg/match` and `internal/autotag`.

### Behavior / compatibility
- Matching semantics are unchanged. The preload path and the
  reader-based fallback produce identical results for any given
  (path, entity set). 42 table-driven tests run each scenario
  through both paths to lock that invariant in.
- Scraper behavior is unchanged — it still uses the per-call
  `QueryForAutoTag` prefilter because preloading for a single scene
  would be wasteful.
- Specific-entity auto-tag (`autoTagSpecific`, not file-based) is
  untouched. It already used the inverse direction (`PathToImagesFn`
  etc.) which is well-suited to that shape.

### Code cost
The changes are mostly in `pkg/match/cache.go`, `pkg/match/path.go`,
`internal/autotag/{scene,image,gallery,tagger}.go`, and
`internal/manager/task_autotag.go`. The per-match WithTxn refactor is
the biggest conceptual change; the rest is additive.

## Testing

- `pkg/match/path_semantic_test.go` — 42 subtests (each scenario run
  through both the preloaded and the fallback path) plus 4 prefix-
  index edge cases (single-letter-first-word, alias prefix distinct
  from name, alias-bucket dedup).
- `pkg/match/cache_test.go` — direct tests for `firstTwoRunesLower`,
  regex memoisation (hit/miss/nil-cache), and `Preload*`
  structural correctness (ignore_auto_tag exclusion, bucket
  population, alwaysCheck for single-letter names, idempotency).
- Existing `internal/autotag/{scene,image,gallery}_test.go` mock-
  based tests continue to exercise the scraper-side fallback flow
  end-to-end (`*AtPath` method → LoadPerformerIDs → UpdatePartial).
- All tests pass with `-race`.

## Commits (in order)

- Speed up file-based auto-tag
- Use sync.Map instead of LRU for the per-job regexp cache
- Add autotag benchmark tool (`scripts/bench_autotag.sh`)
- Autotag uses double the number of automated workers as others

## Bulk pipeline

A second round, measured against the pipeline above on a real library:
449,878 scenes, images and galleries, 817 performers, 289 studios and 385
tags, on Apple Silicon.

| Run | Before | After | Speedup |
|---|---|---|---|
| All performers, nothing to add | 13.4s | 0.64s | 21× |
| All performers, studios and tags, nothing to add | 24.3s | 0.79s | 31× |
| All performers, studios and tags, 637,896 links added | 66.3s | 4.3s | 15× |
| One performer, 29,215 links added | 5.2s | 0.77s | 7× |
| One tag, 21,813 links added | 4.9s | 0.64s | 8× |
| One studio, 701 set | 2.2s | 0.64s | 3× |

For each of the runs that add anything, the database that each build leaves
behind was compared: the performer and tag links and the studios are
identical.

### What changed

1. **Names are matched without a regular expression.** `nameMatcher`
   (`pkg/match/name_matcher.go`) finds a name by searching for it and then
   checking its boundaries, and gives exactly the results of the regular
   expression from `nameToRegexp`, including which of several matches is the
   last. Running the regexp for every candidate against every path was most
   of the CPU time of a run. A name with a form that it doesn't handle (empty,
   or with leading, trailing or doubled spaces) is still matched with the
   regexp. `PathToPerformers`, `PathToStudio` and `PathToTags`, which the
   scraper uses, match with it too.

2. **Directories are matched once.** `BulkMatcher` (`pkg/match/bulk.go`)
   holds all of the entities, and matches the directory part of a path once
   for all of the files in it, then only the base name of each file. This
   relies on a name not being able to match across a path separator, and on a
   name only being found where it is a candidate. Entities with a name or
   alias where that doesn't hold - one containing the path separator, or not
   beginning with two word characters - are matched against the whole of each
   path instead. It replaces the preloaded sets and prefix index that `Cache`
   had.

3. **Objects are loaded and updated a batch at a time.**
   `models.AutoTagBulkReaderWriter` (`pkg/sqlite/autotag_bulk.go`) loads the
   path, studio and existing performer and tag IDs of 1,000 objects in three
   queries, rather than loading each object in full and its relationships
   one object at a time. What is added to a batch is written in a single
   transaction using prepared statements, rather than in a transaction, and
   several statements, for each link. If that transaction fails, the objects
   in it are updated individually, so that one bad update doesn't lose the
   rest. `autotag.BulkTagger` (`internal/autotag/bulk.go`) ties these
   together.

4. **There is one pipeline.** Auto-tagging with specific performers, studios
   or tags used to search every path once for each of them, with a regular
   expression run by the database. It now loads just those entities and goes
   through the files in the same way as auto-tagging with all of them, so its
   cost no longer grows with the number of entities. The code that it used,
   and the methods that tagged a single object, are gone: `Tagger`, and
   `PathToScenesFn`, `PathToImagesFn` and `PathToGalleriesFn`.

5. **The job waits for its workers.** Previously the job could report that it
   had finished while up to 4,000 queued galleries were still being tagged.

### Behaviour

Matching is unchanged, with these notes:

- Auto-tagging with all entities only looks for an entity where one of its
  names begins with the same two letters or digits as a word in the path, as
  it always has. That comes from how candidates were once queried for, and
  means that a name like "X" or "(foo)" is never found. Auto-tagging with
  specific entities has never had that limit, and still doesn't:
  `BulkEntities.CandidatesByPrefix` is what selects between the two.
- When auto-tagging with several specific studios, a path that matches more
  than one of them now gets the one whose name is furthest along the path,
  as it does when auto-tagging with all studios. It used to get whichever
  was processed first. Nothing in the UI auto-tags with several specific
  studios.

### Testing

- `pkg/match/name_matcher_test.go`: a table of names and paths with the
  expected position of the match, and a check against the regular expression
  for 100,000 random names and paths.
- `pkg/match/bulk_test.go`: a table of paths with the performers, studio and
  tags that each is expected to match, for both ways of finding candidates,
  and a check of random names and paths against a definition of matching
  written out in the test.
- `pkg/match/path_semantic_test.go`: tables of expected matches, each run
  through `PathToPerformers`, `PathToStudio` and `PathToTags` and through a
  `BulkMatcher`.
- `internal/autotag/bulk_test.go`: `BulkTagger` with an in-memory store: the
  generated tables of paths that must and must not match, what is added to
  objects that already have performers, tags or a studio, and what happens
  when an update fails.
- `internal/autotag/integration_test.go` and `bulk_integration_test.go`
  (integration): `BulkTagger` against a real database, with the expected
  result for every object.
