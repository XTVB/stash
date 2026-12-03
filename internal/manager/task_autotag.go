package manager

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/autotag"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/image"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/match"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/scene"
	"github.com/stashapp/stash/pkg/sliceutil"
)

type autoTagJob struct {
	repository models.Repository
	input      AutoTagMetadataInput
}

// autoTagWildcard is given in place of the IDs of performers, studios or
// tags, to auto-tag with all of them.
const autoTagWildcard = "*"

func (j *autoTagJob) Execute(ctx context.Context, progress *job.Progress) error {
	begin := time.Now()

	j.autoTag(ctx, progress)

	logger.Infof("Finished auto-tag after %s", time.Since(begin).String())
	return nil
}

// isFileBasedAutoTag returns true if the input is to auto-tag with all of
// each kind of entity that it includes, rather than with specific ones.
func (j *autoTagJob) isFileBasedAutoTag(input AutoTagMetadataInput) bool {
	performerIds := input.Performers
	studioIds := input.Studios
	tagIds := input.Tags

	return (len(performerIds) == 0 || performerIds[0] == autoTagWildcard) && (len(studioIds) == 0 || studioIds[0] == autoTagWildcard) && (len(tagIds) == 0 || tagIds[0] == autoTagWildcard)
}

// autoTag tags the scenes, images and galleries in the paths of the input
// with the performers, studios and tags of the input.
//
// Whether it is given specific performers, studios and tags or all of them,
// it works through the files, matching each against all of the entities at
// once. Auto-tagging with specific entities differs in one way, to keep the
// behaviour that it has always had: an entity is found wherever its name is,
// including a name that doesn't begin with two letters or digits, which is
// otherwise not looked for. See match.BulkEntities.CandidatesByPrefix.
func (j *autoTagJob) autoTag(ctx context.Context, progress *job.Progress) {
	input := j.input
	r := j.repository

	loadBegin := time.Now()

	var entities match.BulkEntities
	if err := r.WithReadTxn(ctx, func(ctx context.Context) error {
		var err error

		entities.Performers, err = j.loadPerformers(ctx, input.Performers)
		if err != nil {
			return err
		}

		entities.Studios, err = j.loadStudios(ctx, input.Studios)
		if err != nil {
			return err
		}

		entities.Tags, err = j.loadTags(ctx, input.Tags)
		return err
	}); err != nil {
		if !job.IsCancelled(ctx) {
			logger.Errorf("auto-tag error: %v", err)
		}
		return
	}

	entities.CandidatesByPrefix = j.isFileBasedAutoTag(input)

	logger.Infof("Loaded %d performers, %d studios, %d tags for auto-tag in %s", len(entities.Performers), len(entities.Studios), len(entities.Tags), time.Since(loadBegin))

	if len(entities.Performers)+len(entities.Studios)+len(entities.Tags) == 0 {
		logger.Info("Nothing to auto-tag with")
		return
	}

	t := autoTagFilesTask{
		paths:      input.Paths,
		progress:   progress,
		repository: r,
		tagger: &autotag.BulkTagger{
			TxnManager: r.TxnManager,
			Matcher:    match.NewBulkMatcher(entities),
			Performers: len(entities.Performers) > 0,
			Studios:    len(entities.Studios) > 0,
			Tags:       len(entities.Tags) > 0,
		},
	}

	t.process(ctx)
}

// autoTagIDs returns the IDs that the strings hold. It returns true instead
// if they include the wildcard. A string that isn't an ID is logged, and left
// out.
func autoTagIDs(kind string, ids []string) (ret []int, all bool) {
	for _, id := range ids {
		if id == autoTagWildcard {
			return nil, true
		}

		idInt, err := strconv.Atoi(id)
		if err != nil {
			logger.Errorf("auto-tag error: parsing %s id %s: %v", kind, id, err)
			continue
		}

		ret = sliceutil.AppendUnique(ret, idInt)
	}

	return ret, false
}

// findAutoTagEntities returns the performers, studios or tags with the given
// IDs. Those that don't exist, and those that are set to be ignored by
// auto-tag, are logged and left out. ignored returns the name of an entity,
// and whether it is set to be ignored.
func findAutoTagEntities[T any](ctx context.Context, kind string, ids []int, find func(ctx context.Context, id int) (*T, error), ignored func(*T) (string, bool)) ([]*T, error) {
	var ret []*T
	for _, id := range ids {
		entity, err := find(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("finding %s id %d: %w", kind, id, err)
		}

		if entity == nil {
			logger.Errorf("auto-tag error: %s with id %d not found", kind, id)
			continue
		}

		if name, ignore := ignored(entity); ignore {
			logger.Infof("Skipping %s %s because auto-tag is disabled", kind, name)
			continue
		}

		ret = append(ret, entity)
	}

	return ret, nil
}

// loadPerformers returns the performers to auto-tag with: those with the
// given IDs, or all performers if the wildcard is given. Performers that are
// set to be ignored by auto-tag are left out.
func (j *autoTagJob) loadPerformers(ctx context.Context, ids []string) ([]*models.Performer, error) {
	r := j.repository

	idInts, all := autoTagIDs("performer", ids)
	if all {
		ret, err := match.AutoTagPerformers(ctx, r.Performer)
		if err != nil {
			return nil, fmt.Errorf("querying performers: %w", err)
		}
		return ret, nil
	}

	return findAutoTagEntities(ctx, "performer", idInts, r.Performer.Find, func(p *models.Performer) (string, bool) {
		return p.Name, p.IgnoreAutoTag
	})
}

// loadStudios returns the studios to auto-tag with, and their aliases. See
// loadPerformers.
func (j *autoTagJob) loadStudios(ctx context.Context, ids []string) ([]match.BulkStudio, error) {
	r := j.repository

	idInts, all := autoTagIDs("studio", ids)
	if all {
		ret, err := match.AutoTagStudios(ctx, r.Studio)
		if err != nil {
			return nil, fmt.Errorf("querying studios: %w", err)
		}
		return ret, nil
	}

	studios, err := findAutoTagEntities(ctx, "studio", idInts, r.Studio.Find, func(s *models.Studio) (string, bool) {
		return s.Name, s.IgnoreAutoTag
	})
	if err != nil {
		return nil, err
	}

	ret, err := match.WithStudioAliases(ctx, r.Studio, studios)
	if err != nil {
		return nil, fmt.Errorf("getting studio aliases: %w", err)
	}

	return ret, nil
}

// loadTags returns the tags to auto-tag with, and their aliases. See
// loadPerformers.
func (j *autoTagJob) loadTags(ctx context.Context, ids []string) ([]match.BulkTag, error) {
	r := j.repository

	idInts, all := autoTagIDs("tag", ids)
	if all {
		ret, err := match.AutoTagTags(ctx, r.Tag)
		if err != nil {
			return nil, fmt.Errorf("querying tags: %w", err)
		}
		return ret, nil
	}

	tags, err := findAutoTagEntities(ctx, "tag", idInts, r.Tag.Find, func(t *models.Tag) (string, bool) {
		return t.Name, t.IgnoreAutoTag
	})
	if err != nil {
		return nil, err
	}

	ret, err := match.WithTagAliases(ctx, r.Tag, tags)
	if err != nil {
		return nil, fmt.Errorf("getting tag aliases: %w", err)
	}

	return ret, nil
}

type autoTagFilesTask struct {
	paths []string

	progress   *job.Progress
	repository models.Repository
	tagger     *autotag.BulkTagger

	// processed is the number of objects that have been auto-tagged
	processed      int
	processedMutex sync.Mutex
}

func (t *autoTagFilesTask) makeSceneFilter() *models.SceneFilterType {
	ret := scene.FilterFromPaths(t.paths)

	organized := false
	ret.Organized = &organized

	return ret
}

func (t *autoTagFilesTask) makeImageFilter() *models.ImageFilterType {
	ret := &models.ImageFilterType{}
	or := ret
	sep := string(filepath.Separator)

	for _, p := range t.paths {
		if !strings.HasSuffix(p, sep) {
			p += sep
		}

		if ret.Path == nil {
			or = ret
		} else {
			newOr := &models.ImageFilterType{}
			or.Or = newOr
			or = newOr
		}

		or.Path = &models.StringCriterionInput{
			Modifier: models.CriterionModifierEquals,
			Value:    p + "%",
		}
	}

	organized := false
	ret.Organized = &organized

	return ret
}

func (t *autoTagFilesTask) makeGalleryFilter() *models.GalleryFilterType {
	ret := &models.GalleryFilterType{}

	or := ret
	sep := string(filepath.Separator)

	if len(t.paths) == 0 {
		ret.Path = &models.StringCriterionInput{
			Modifier: models.CriterionModifierNotNull,
		}
	}

	for _, p := range t.paths {
		if !strings.HasSuffix(p, sep) {
			p += sep
		}

		if ret.Path == nil {
			or = ret
		} else {
			newOr := &models.GalleryFilterType{}
			or.Or = newOr
			or = newOr
		}

		or.Path = &models.StringCriterionInput{
			Modifier: models.CriterionModifierEquals,
			Value:    p + "%",
		}
	}

	organized := false
	ret.Organized = &organized

	return ret
}

func (t *autoTagFilesTask) getCount(ctx context.Context) (int, error) {
	r := t.repository

	pp := 0
	findFilter := &models.FindFilterType{
		PerPage: &pp,
	}

	sceneResults, err := r.Scene.Query(ctx, models.SceneQueryOptions{
		QueryOptions: models.QueryOptions{
			FindFilter: findFilter,
			Count:      true,
		},
		SceneFilter: t.makeSceneFilter(),
	})
	if err != nil {
		return 0, fmt.Errorf("getting scene count: %w", err)
	}

	sceneCount := sceneResults.Count

	imageResults, err := r.Image.Query(ctx, models.ImageQueryOptions{
		QueryOptions: models.QueryOptions{
			FindFilter: findFilter,
			Count:      true,
		},
		ImageFilter: t.makeImageFilter(),
	})
	if err != nil {
		return 0, fmt.Errorf("getting image count: %w", err)
	}

	imageCount := imageResults.Count

	_, galleryCount, err := r.Gallery.Query(ctx, t.makeGalleryFilter(), findFilter)
	if err != nil {
		return 0, fmt.Errorf("getting gallery count: %w", err)
	}

	return sceneCount + imageCount + galleryCount, nil
}

// autoTagBatchSize is the number of scenes, images or galleries that are
// loaded, matched and updated together.
const autoTagBatchSize = 1000

// autoTagIDsFunc returns the IDs of the next batch of objects to auto-tag:
// those with the lowest IDs that are greater than lastID.
type autoTagIDsFunc func(ctx context.Context, lastID int) ([]int, error)

func (t *autoTagFilesTask) sceneIDs(ctx context.Context, lastID int) ([]int, error) {
	filter := t.makeSceneFilter()
	if lastID != 0 {
		filter = &models.SceneFilterType{
			ID: &models.IntCriterionInput{
				Value:    lastID,
				Modifier: models.CriterionModifierGreaterThan,
			},
			And: filter,
		}
	}

	result, err := t.repository.Scene.Query(ctx, scene.QueryOptions(filter, models.KeysetFindFilter(autoTagBatchSize), false))
	if err != nil {
		return nil, err
	}

	return result.IDs, nil
}

func (t *autoTagFilesTask) imageIDs(ctx context.Context, lastID int) ([]int, error) {
	filter := t.makeImageFilter()
	if lastID != 0 {
		filter = &models.ImageFilterType{
			ID: &models.IntCriterionInput{
				Value:    lastID,
				Modifier: models.CriterionModifierGreaterThan,
			},
			And: filter,
		}
	}

	result, err := t.repository.Image.Query(ctx, image.QueryOptions(filter, models.KeysetFindFilter(autoTagBatchSize), false))
	if err != nil {
		return nil, err
	}

	return result.IDs, nil
}

func (t *autoTagFilesTask) galleryIDs(ctx context.Context, lastID int) ([]int, error) {
	filter := t.makeGalleryFilter()
	if lastID != 0 {
		filter = &models.GalleryFilterType{
			ID: &models.IntCriterionInput{
				Value:    lastID,
				Modifier: models.CriterionModifierGreaterThan,
			},
			And: filter,
		}
	}

	galleries, _, err := t.repository.Gallery.Query(ctx, filter, models.KeysetFindFilter(autoTagBatchSize))
	if err != nil {
		return nil, err
	}

	ids := make([]int, len(galleries))
	for i, g := range galleries {
		ids[i] = g.ID
	}

	return ids, nil
}

// addProcessed records that n more objects have been auto-tagged.
func (t *autoTagFilesTask) addProcessed(n int) {
	t.processedMutex.Lock()
	defer t.processedMutex.Unlock()

	t.processed += n
	t.progress.SetProcessed(t.processed)
}

// processSubjects auto-tags all of one kind of object. The objects are read
// in batches, in order of their IDs, and the batches are auto-tagged
// concurrently. It returns once all of them have been auto-tagged, or the
// job is cancelled.
func (t *autoTagFilesTask) processSubjects(ctx context.Context, subjects autotag.BulkSubjects, nextIDs autoTagIDsFunc) {
	if job.IsCancelled(ctx) {
		return
	}

	tagger := t.tagger
	workers := IOBoundParallelism(config.GetInstance())
	logger.Infof("Auto-tagging %ss (workers=%d)...", subjects.Type, workers)

	batches := make(chan []int, workers)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			defer func() {
				if p := recover(); p != nil {
					logger.Errorf("panic while auto-tagging %ss: %v", subjects.Type, p)
					logger.Errorf(string(debug.Stack()))

					// keep receiving, so that the reader isn't blocked
					for range batches {
					}
				}
			}()

			worker := tagger.Matcher.NewWorker()

			for ids := range batches {
				if job.IsCancelled(ctx) {
					continue
				}

				if err := tagger.Tag(ctx, worker, subjects, ids); err != nil && !job.IsCancelled(ctx) {
					logger.Errorf("auto-tag error: %v", err)
				}

				t.addProcessed(len(ids))
			}
		}()
	}

	// wait for the batches that have been queued to finish
	defer wg.Wait()
	defer close(batches)

	r := t.repository

	// each read is of a single batch, and cancellation is checked between
	// batches: a cancellable context makes the database driver start a
	// goroutine for every row it reads
	readCtx := context.WithoutCancel(ctx)

	var lastID, queued int
	for {
		if job.IsCancelled(ctx) {
			logger.Info("Stopping auto-tag due to user request")
			return
		}

		var ids []int
		if err := r.WithReadTxn(readCtx, func(ctx context.Context) error {
			var err error
			ids, err = nextIDs(ctx, lastID)
			return err
		}); err != nil {
			if !job.IsCancelled(ctx) {
				logger.Errorf("error querying %ss for auto-tag: %v", subjects.Type, err)
			}
			return
		}

		if len(ids) > 0 {
			select {
			case batches <- ids:
			case <-ctx.Done():
				return
			}
		}

		if len(ids) < autoTagBatchSize {
			return
		}

		lastID = ids[len(ids)-1]
		queued += len(ids)
		if queued%(autoTagBatchSize*10) == 0 {
			logger.Infof("Processed %d %ss...", queued, subjects.Type)
		}
	}
}

func (t *autoTagFilesTask) process(ctx context.Context) {
	if err := t.repository.WithReadTxn(ctx, func(ctx context.Context) error {
		total, err := t.getCount(ctx)
		if err != nil {
			return err
		}

		t.progress.SetTotal(total)
		logger.Infof("Starting auto-tag of %d files", total)

		return nil
	}); err != nil {
		if !job.IsCancelled(ctx) {
			logger.Errorf("error getting file count for auto-tag task: %v", err)
		}
		return
	}

	r := t.repository

	scenes, scenesOK := r.Scene.(models.AutoTagBulkReaderWriter)
	images, imagesOK := r.Image.(models.AutoTagBulkReaderWriter)
	galleries, galleriesOK := r.Gallery.(models.AutoTagBulkReaderWriter)
	if !scenesOK || !imagesOK || !galleriesOK {
		logger.Errorf("auto-tag error: the database does not support auto-tagging in bulk")
		return
	}

	t.progress.ExecuteTask("Auto-tagging scenes", func() {
		t.processSubjects(ctx, autotag.SceneSubjects(scenes), t.sceneIDs)
	})
	t.progress.ExecuteTask("Auto-tagging images", func() {
		t.processSubjects(ctx, autotag.ImageSubjects(images), t.imageIDs)
	})
	t.progress.ExecuteTask("Auto-tagging galleries", func() {
		t.processSubjects(ctx, autotag.GallerySubjects(galleries), t.galleryIDs)
	})
}
