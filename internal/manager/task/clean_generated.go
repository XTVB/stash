package task

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/remeh/sizedwaitgroup"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/gallery"
	"github.com/stashapp/stash/pkg/job"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/models/paths"
)

type CleanGeneratedOptions struct {
	BlobFiles bool `json:"blobs"`

	Sprites     bool `json:"sprites"`
	Screenshots bool `json:"screenshots"`
	Transcodes  bool `json:"transcodes"`

	Markers bool `json:"markers"`

	ImageThumbnails bool `json:"imageThumbnails"`

	GalleryCovers bool `json:"galleryCovers"`

	DryRun bool `json:"dryRun"`
}

type BlobCleaner interface {
	EntryExists(ctx context.Context, checksum string) (bool, error)
}

type CleanGeneratedJob struct {
	Options CleanGeneratedOptions

	Paths                    *paths.Paths
	BlobsStorageType         config.BlobsStorageType
	VideoFileNamingAlgorithm models.HashAlgorithm

	BlobCleaner BlobCleaner
	Repository  models.Repository

	// Parallelism is the number of directories that are read at the same
	// time, where the files are spread over many directories. They are read
	// one at a time if it is less than 2.
	Parallelism int

	dryRunPrefix  string
	totalTasks    int
	tasksComplete int

	// what was in use when the task started, where the stores can list it.
	// See inUse.
	sceneHashes    inUse[struct{}]
	imageChecksums inUse[struct{}]
	markerSeconds  inUse[map[int]struct{}]
	blobChecksums  inUse[struct{}]
}

// inUse holds the hashes that the database had entries for when it was
// loaded. It lets a generated file be recognised as being in use without a
// query for each file, which is nearly all of the time that this task takes
// on a large library.
//
// It is only used to decide that a file is in use. A file that isn't in it is
// checked for with a query before it is deleted, since the entry for it may
// have been added since.
type inUse[T any] struct {
	once   sync.Once
	values map[string]T
}

// get returns the value for the hash, loading the values if they have not
// been loaded. It returns false if the hash was not in use when they were
// loaded, or they could not be loaded. It is safe for concurrent use.
func (u *inUse[T]) get(ctx context.Context, j *CleanGeneratedJob, hash string, load func(ctx context.Context) (map[string]T, error)) (T, bool) {
	u.once.Do(func() {
		if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
			var err error
			u.values, err = load(ctx)
			return err
		}); err != nil {
			// every file is checked for individually instead
			if !errors.Is(err, context.Canceled) {
				logger.Debugf("error loading entries for cleaning generated files: %v", err)
			}
			u.values = nil
		}
	})

	ret, found := u.values[hash]
	return ret, found
}

// release frees the values once the files that they are for have been
// cleaned, so that they aren't held for the rest of the task. It must not be
// called while get may be.
func (u *inUse[T]) release() {
	u.values = nil
}

// sceneFingerprintType returns the type of fingerprint that the generated
// files of scenes are named for.
func (j *CleanGeneratedJob) sceneFingerprintType() string {
	if j.VideoFileNamingAlgorithm == models.HashAlgorithmMd5 {
		return models.FingerprintTypeMD5
	}

	return models.FingerprintTypeOshash
}

// sceneHashInUse returns true if there was a scene with the hash when the
// task started. If it returns false, there may still be one.
func (j *CleanGeneratedJob) sceneHashInUse(ctx context.Context, hash string) bool {
	_, found := j.sceneHashes.get(ctx, j, hash, func(ctx context.Context) (map[string]struct{}, error) {
		lister, ok := j.Repository.Scene.(models.ObjectFingerprintLister)
		if !ok {
			return nil, nil
		}
		return lister.AllFingerprints(ctx, j.sceneFingerprintType())
	})
	return found
}

// imageChecksumInUse returns true if there was an image with the checksum
// when the task started. If it returns false, there may still be one.
func (j *CleanGeneratedJob) imageChecksumInUse(ctx context.Context, checksum string) bool {
	_, found := j.imageChecksums.get(ctx, j, checksum, func(ctx context.Context) (map[string]struct{}, error) {
		lister, ok := j.Repository.Image.(models.ObjectFingerprintLister)
		if !ok {
			return nil, nil
		}
		return lister.AllFingerprints(ctx, models.FingerprintTypeMD5)
	})
	return found
}

// markerInUse returns true if a scene with the hash had a marker at the time,
// in seconds, when the task started. If it returns false, it may still have
// one.
func (j *CleanGeneratedJob) markerInUse(ctx context.Context, sceneHash string, seconds int) bool {
	markers, _ := j.markerSeconds.get(ctx, j, sceneHash, func(ctx context.Context) (map[string]map[int]struct{}, error) {
		lister, ok := j.Repository.SceneMarker.(models.SceneMarkerSecondsLister)
		if !ok {
			return nil, nil
		}
		return lister.AllSecondsBySceneFingerprint(ctx, j.sceneFingerprintType())
	})

	_, found := markers[seconds]
	return found
}

// blobInUse returns true if there was a blob entry with the checksum when the
// task started. If it returns false, there may still be one.
func (j *CleanGeneratedJob) blobInUse(ctx context.Context, checksum string) bool {
	_, found := j.blobChecksums.get(ctx, j, checksum, func(ctx context.Context) (map[string]struct{}, error) {
		lister, ok := j.BlobCleaner.(models.BlobChecksumLister)
		if !ok {
			return nil, nil
		}
		return lister.AllChecksums(ctx)
	})
	return found
}

func (j *CleanGeneratedJob) deleteFile(path string) {
	if j.Options.DryRun {
		logger.Debugf("would delete file: %s", path)
		return
	}

	if err := os.Remove(path); err != nil {
		logger.Errorf("error deleting file %s: %v", path, err)
	}
}

func (j *CleanGeneratedJob) deleteDir(path string) {
	if j.Options.DryRun {
		logger.Debugf("would delete file: %s", path)
		return
	}

	if err := os.RemoveAll(path); err != nil {
		logger.Errorf("error deleting directory %s: %v", path, err)
	}
}

func (j *CleanGeneratedJob) countTasks() int {
	tasks := 0

	if j.Options.BlobFiles {
		tasks++
	}
	if j.Options.Sprites {
		tasks++
	}
	if j.Options.Screenshots {
		tasks++
	}
	if j.Options.Transcodes {
		tasks++
	}
	if j.Options.Markers {
		tasks++
	}
	if j.Options.ImageThumbnails {
		tasks++
	}
	if j.Options.GalleryCovers {
		tasks++
	}
	return tasks
}

func (j *CleanGeneratedJob) taskComplete(progress *job.Progress) {
	j.tasksComplete++
	progress.SetPercent(float64(j.tasksComplete) / float64(j.totalTasks))
}

func (j *CleanGeneratedJob) logError(err error) {
	if !errors.Is(err, context.Canceled) {
		logger.Error(err)
	}
}

func (j *CleanGeneratedJob) Execute(ctx context.Context, progress *job.Progress) error {
	j.tasksComplete = 0

	if !j.BlobsStorageType.IsValid() {
		return fmt.Errorf("invalid blobs storage type: %s", j.BlobsStorageType)
	}

	if !j.VideoFileNamingAlgorithm.IsValid() {
		return fmt.Errorf("invalid video file naming algorithm: %s", j.VideoFileNamingAlgorithm)
	}

	if j.Options.DryRun {
		j.dryRunPrefix = "[dry run] "
	}

	logger.Infof("Cleaning generated files %s", j.dryRunPrefix)

	j.totalTasks = j.countTasks()

	if j.Options.BlobFiles {
		progress.ExecuteTask("Cleaning blob files", func() {
			if err := j.cleanBlobFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning blob files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	j.blobChecksums.release()

	if j.Options.Sprites {
		progress.ExecuteTask("Cleaning sprite files", func() {
			if err := j.cleanSpriteFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning sprite files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	if j.Options.Screenshots {
		progress.ExecuteTask("Cleaning screenshot files", func() {
			if err := j.cleanScreenshotFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning screenshot files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	if j.Options.Transcodes {
		progress.ExecuteTask("Cleaning transcode files", func() {
			if err := j.cleanTranscodeFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning transcode files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	if j.Options.Markers {
		progress.ExecuteTask("Cleaning marker files", func() {
			if err := j.cleanMarkerFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning marker files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	j.sceneHashes.release()
	j.markerSeconds.release()

	if j.Options.ImageThumbnails {
		progress.ExecuteTask("Cleaning thumbnail files", func() {
			if err := j.cleanThumbnailFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning thumbnail files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	j.imageChecksums.release()

	if j.Options.GalleryCovers {
		progress.ExecuteTask("Cleaning gallery cover files", func() {
			if err := j.cleanGalleryCoverFiles(ctx, progress); err != nil {
				j.logError(fmt.Errorf("error cleaning gallery cover files: %w", err))
			}
		})
		j.taskComplete(progress)
	}

	if job.IsCancelled(ctx) {
		logger.Info("Stopping due to user request")
		return nil
	}

	logger.Infof("Finished cleaning generated files")
	return nil
}

func (j *CleanGeneratedJob) setTaskProgress(taskProgress float64, progress *job.Progress) {
	progress.SetPercent((float64(j.tasksComplete) + taskProgress) / float64(j.totalTasks))
}

func (j *CleanGeneratedJob) logDelete(format string, args ...interface{}) {
	logger.Infof(j.dryRunPrefix+format, args...)
}

// estimates the progress by the hash prefix - first two characters
// this is a rough estimate, but it's better than nothing
// the prefix ranges from 00 to ff
func (j *CleanGeneratedJob) estimateProgress(hashPrefix string) (float64, error) {
	toInt, err := strconv.ParseInt(hashPrefix, 16, 64)
	if err != nil {
		return 0, err
	}

	const total = 256 // ff
	return float64(toInt) / total, nil
}

func (j *CleanGeneratedJob) setProgressFromFilename(prefix string, progress *job.Progress) {
	p, err := j.estimateProgress(prefix)
	if err != nil {
		logger.Errorf("error estimating progress: %v", err)
		return
	}
	j.setTaskProgress(p, progress)
}

func (j *CleanGeneratedJob) getIntraFolderPrefix(basename string) (string, error) {
	var hash string
	_, err := fmt.Sscanf(basename, "%2x", &hash)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) getBlobFileHash(basename string) (string, error) {
	var hash string
	_, err := fmt.Sscanf(basename, "%32x", &hash)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

// walkConcurrently walks the file tree at root, calling fn for each file and
// directory in it as filepath.WalkDir does, except that the directories
// directly within root are walked concurrently. fn must be safe for
// concurrent use. The progress of the task is set from the number of those
// directories that have been walked.
//
// The files that are named for a hash are stored in a directory for each
// prefix of the hash, so there are a great many directories to read. Reading
// them is most of what is left of cleaning once the entries are known.
func (j *CleanGeneratedJob) walkConcurrently(ctx context.Context, root string, progress *job.Progress, fn fs.WalkDirFunc) error {
	// fn may end the walk without it having failed
	ignoreSkip := func(err error) error {
		if errors.Is(err, fs.SkipDir) || errors.Is(err, fs.SkipAll) {
			return nil
		}
		return err
	}

	info, err := os.Lstat(root)
	if err != nil {
		return fn(root, nil, err)
	}

	rootEntry := fs.FileInfoToDirEntry(info)
	if err := fn(root, rootEntry, nil); err != nil || !info.IsDir() {
		return ignoreSkip(err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		// as filepath.WalkDir does, report the error, then carry on with
		// what was read if it is ignored
		if err := fn(root, rootEntry, err); err != nil {
			return ignoreSkip(err)
		}
	}

	var dirs []string
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if entry.IsDir() {
			dirs = append(dirs, path)
			continue
		}

		if err := fn(path, entry, nil); err != nil {
			return ignoreSkip(err)
		}
	}

	var (
		mu       sync.Mutex
		firstErr error
		done     int
	)

	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()

		return firstErr != nil
	}

	wg := sizedwaitgroup.New(max(1, j.Parallelism))
	for _, dir := range dirs {
		// don't start on any more directories once the walk has failed
		if failed() {
			break
		}

		wg.Add()
		go func() {
			defer wg.Done()

			err := filepath.WalkDir(dir, fn)

			mu.Lock()
			defer mu.Unlock()

			if err != nil && firstErr == nil {
				firstErr = err
			}

			done++
			j.setTaskProgress(float64(done)/float64(len(dirs)), progress)
		}()
	}

	wg.Wait()

	return firstErr
}

func (j *CleanGeneratedJob) cleanBlobFiles(ctx context.Context, progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	if j.BlobsStorageType != config.BlobStorageTypeFilesystem {
		logger.Debugf("skipping blob file cleanup, storage type is not filesystem")
		return nil
	}

	logger.Infof("Cleaning blob files")

	// walk through the blob directory
	if err := j.walkConcurrently(ctx, j.Paths.Blobs, progress, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		if info.IsDir() {
			if path == j.Paths.Blobs {
				return nil
			}

			// ignore any directory that isn't a two character hash prefix
			_, err := j.getIntraFolderPrefix(info.Name())
			if err != nil {
				logger.Warnf("Ignoring unknown directory: %s", path)
				return fs.SkipDir
			}

			return nil
		}

		blobname := info.Name()

		// ignore any files that aren't a 32 character hash
		_, err = j.getBlobFileHash(blobname)
		if err != nil {
			logger.Warnf("ignoring unknown blob file: %s", blobname)
			return nil
		}

		if j.blobInUse(ctx, blobname) {
			return nil
		}

		// if blob entry does not exist, delete the file
		if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
			exists, err := j.BlobCleaner.EntryExists(ctx, blobname)
			if err != nil {
				return err
			}

			if !exists {
				j.logDelete("deleting unused blob file: %s", blobname)
				j.deleteFile(path)
			}

			return nil
		}); err != nil {
			logger.Errorf("error checking blob entry: %v", err)
			return nil
		}

		return nil
	}); err != nil {
		return err
	}

	// remove empty hash prefix subdirectories
	j.removeEmptyDirs(j.Paths.Blobs)

	return nil
}

func (j *CleanGeneratedJob) removeEmptyDirs(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		dirPath := filepath.Join(root, entry.Name())
		subEntries, err := os.ReadDir(dirPath)
		if err != nil {
			continue
		}

		if len(subEntries) == 0 {
			j.logDelete("removing empty directory: %s", entry.Name())
			j.deleteDir(dirPath)
		}
	}
}

func (j *CleanGeneratedJob) getScenesWithHash(ctx context.Context, hash string) ([]*models.Scene, error) {
	fp := models.Fingerprint{
		Type:        j.sceneFingerprintType(),
		Fingerprint: hash,
	}

	return j.Repository.Scene.FindByFingerprints(ctx, []models.Fingerprint{fp})
}

const (
	md5Length    = 32
	oshashLength = 16
)

func (j *CleanGeneratedJob) hashPatternPrefix() string {
	hashLen := oshashLength
	if j.VideoFileNamingAlgorithm == models.HashAlgorithmMd5 {
		hashLen = md5Length
	}

	return fmt.Sprintf("%%%dx", hashLen)
}

func (j *CleanGeneratedJob) getSpriteFileHash(basename string) (string, error) {
	patternPrefix := j.hashPatternPrefix()
	spritePattern := patternPrefix + "_sprite.jpg"

	var hash string
	_, err := fmt.Sscanf(basename, spritePattern, &hash)
	if err != nil {
		// also try thumbs
		thumbPattern := patternPrefix + "_thumbs.vtt"
		_, err = fmt.Sscanf(basename, thumbPattern, &hash)

		if err != nil {
			return "", err
		}
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) cleanSpriteFiles(ctx context.Context, progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	logger.Infof("Cleaning sprite files")

	// walk through the sprite directory
	if err := filepath.WalkDir(j.Paths.Generated.Vtt, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		if info.IsDir() {
			return nil
		}

		filename := info.Name()

		hash, err := j.getSpriteFileHash(filename)
		if err != nil {
			logger.Warnf("Ignoring unknown sprite file: %s", filename)
			return nil
		}

		j.setProgressFromFilename(hash[0:2], progress)

		if j.sceneHashInUse(ctx, hash) {
			return nil
		}

		var exists []*models.Scene

		if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
			exists, err = j.getScenesWithHash(ctx, hash)
			return err
		}); err != nil {
			logger.Errorf("error checking scene entry for sprite: %v", err)
			return nil
		}

		if len(exists) == 0 {
			j.logDelete("deleting unused sprite file: %s", filename)
			j.deleteFile(path)
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

func (j *CleanGeneratedJob) cleanSceneFiles(ctx context.Context, path string, typ string, getSceneFileHash func(filename string) (string, error), progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	logger.Infof("Cleaning %s files", typ)

	// walk through the sprite directory
	if err := filepath.WalkDir(path, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() {
			return nil
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		filename := info.Name()
		hash, err := getSceneFileHash(filename)
		if err != nil {
			logger.Warnf("Ignoring unknown %s file: %s", typ, filename)
			return nil
		}

		j.setProgressFromFilename(hash[0:2], progress)

		if j.sceneHashInUse(ctx, hash) {
			return nil
		}

		var exists []*models.Scene

		if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
			exists, err = j.getScenesWithHash(ctx, hash)
			return err
		}); err != nil {
			logger.Errorf("error checking scene entry: %v", err)
			return nil
		}

		if len(exists) == 0 {
			j.logDelete("deleting unused %s file: %s", typ, filename)
			j.deleteFile(path)
		}

		return nil
	}); err != nil {
		return err
	}

	return nil
}

func (j *CleanGeneratedJob) getScreenshotFileHash(basename string) (string, error) {
	var hash string
	var ext string
	// include the extension - which could be mp4/jpg/webp
	_, err := fmt.Sscanf(basename, j.hashPatternPrefix()+".%s", &hash, &ext)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) cleanScreenshotFiles(ctx context.Context, progress *job.Progress) error {
	return j.cleanSceneFiles(ctx, j.Paths.Generated.Screenshots, "screenshot", j.getScreenshotFileHash, progress)
}

func (j *CleanGeneratedJob) getTranscodeFileHash(basename string) (string, error) {
	var hash string
	_, err := fmt.Sscanf(basename, j.hashPatternPrefix()+".mp4", &hash)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) cleanTranscodeFiles(ctx context.Context, progress *job.Progress) error {
	return j.cleanSceneFiles(ctx, j.Paths.Generated.Transcodes, "transcode", j.getTranscodeFileHash, progress)
}

func (j *CleanGeneratedJob) getMarkerSceneFileHash(basename string) (string, error) {
	var hash string
	_, err := fmt.Sscanf(basename, j.hashPatternPrefix(), &hash)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) getMarkerFileSeconds(basename string) (int, error) {
	var ret int
	var ext string
	// include the extension - which could be mp4/jpg/webp
	_, err := fmt.Sscanf(basename, "%d.%s", &ret, &ext)
	if err != nil {
		return 0, err
	}

	return ret, nil
}

func (j *CleanGeneratedJob) cleanMarkerFiles(ctx context.Context, progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	logger.Infof("Cleaning marker files")

	var scenes []*models.Scene
	var sceneHash string
	var markers []*models.SceneMarker

	// loaded is false if the scenes and markers for the current directory
	// have yet to be queried for, because the scene was in use when the task
	// started. They are only needed for a file that didn't have a marker
	// then.
	loaded := true

	// loadMarkers gets the markers of the scenes for the current directory
	loadMarkers := func(ctx context.Context) error {
		for _, scene := range scenes {
			thisMarkers, err := j.Repository.SceneMarker.FindBySceneID(ctx, scene.ID)
			if err != nil {
				return fmt.Errorf("error getting markers for scene: %v", err)
			}
			markers = append(markers, thisMarkers...)
		}

		return nil
	}

	// walk through the markers directory
	if err := filepath.WalkDir(j.Paths.Generated.Markers, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		if info.IsDir() {
			// ignore markers directory
			if path == j.Paths.Generated.Markers {
				return nil
			}

			markers = nil

			if filepath.Dir(path) != j.Paths.Generated.Markers {
				logger.Warnf("Ignoring unknown marker directory: %s", path)
				return nil
			}

			sceneHash, err = j.getMarkerSceneFileHash(info.Name())
			if err != nil {
				logger.Warnf("Ignoring unknown marker directory: %s", path)
				return nil
			}

			j.setProgressFromFilename(sceneHash[0:2], progress)

			scenes = nil
			loaded = !j.sceneHashInUse(ctx, sceneHash)
			if !loaded {
				// the scene exists, so the directory is kept
				return nil
			}

			// check if the scene exists
			var walkErr error
			if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
				var err error
				scenes, err = j.getScenesWithHash(ctx, sceneHash)
				if err != nil {
					return fmt.Errorf("error checking scene entry: %v", err)
				}

				if len(scenes) == 0 {
					j.logDelete("deleting unused marker directory: %s", sceneHash)
					j.deleteDir(path)
					// #5911 - we've just deleted the directory, so skip it in the walk to avoid errors
					walkErr = fs.SkipDir
					return nil
				}

				// get the markers now
				return loadMarkers(ctx)
			}); err != nil {
				logger.Error(err.Error())
			}

			return walkErr
		}

		filename := info.Name()
		seconds, err := j.getMarkerFileSeconds(filename)
		if err != nil {
			logger.Warnf("Ignoring unknown marker file: %s", filename)
			return nil
		}

		// scenes should be set by the directory walk
		hash := filepath.Base(filepath.Dir(path))
		if hash != sceneHash {
			logger.Errorf("internal error: scene hash mismatch: %s != %s", hash, sceneHash)
			return nil
		}

		if !loaded {
			if j.markerInUse(ctx, sceneHash, seconds) {
				return nil
			}

			// the marker may have been added since the task started
			loaded = true
			if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
				var err error
				scenes, err = j.getScenesWithHash(ctx, sceneHash)
				if err != nil {
					return fmt.Errorf("error checking scene entry: %v", err)
				}

				return loadMarkers(ctx)
			}); err != nil {
				logger.Error(err.Error())
			}
		}

		if len(scenes) == 0 {
			logger.Errorf("no scenes found for marker file: %s", filename)
			return nil
		}

		// find the marker
		var marker *models.SceneMarker
		for _, m := range markers {
			if int(m.Seconds) == seconds {
				marker = m
				break
			}
		}

		if marker == nil {
			// not found, delete the file
			j.logDelete("deleting unused marker file: %s", filename)
			j.deleteFile(path)
		}

		return nil
	}); err != nil {
		return err
	}

	j.removeEmptyDirs(j.Paths.Generated.Markers)

	return nil
}

func (j *CleanGeneratedJob) getImagesWithHash(ctx context.Context, checksum string) ([]*models.Image, error) {
	var exists []*models.Image
	if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
		// if scene entry does not exist, delete the file
		var err error
		exists, err = j.Repository.Image.FindByChecksum(ctx, checksum)
		return err
	}); err != nil {
		return nil, err
	}

	return exists, nil
}

func (j *CleanGeneratedJob) getThumbnailFileHash(basename string) (string, error) {
	var (
		hash  string
		width int
		ext   string
	)
	// include the extension - which could be jpg/webp
	_, err := fmt.Sscanf(basename, "%32x_%d.%s", &hash, &width, &ext)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash), nil
}

func (j *CleanGeneratedJob) cleanThumbnailFiles(ctx context.Context, progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	logger.Infof("Cleaning image thumbnail files")

	// walk through the thumbnail directory
	if err := j.walkConcurrently(ctx, j.Paths.Generated.Thumbnails, progress, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		if info.IsDir() {
			if path == j.Paths.Generated.Thumbnails {
				return nil
			}

			// ensure the directory is a hash prefix
			_, err := j.getIntraFolderPrefix(info.Name())
			if err != nil {
				logger.Warnf("Ignoring unknown thumbnail directory: %s", path)
				return nil
			}

			return nil
		}

		filename := info.Name()
		checksum, err := j.getThumbnailFileHash(filename)
		if err != nil {
			logger.Warnf("Ignoring unknown thumbnail file: %s", filename)
			return nil
		}

		if j.imageChecksumInUse(ctx, checksum) {
			return nil
		}

		exists, err := j.getImagesWithHash(ctx, checksum)
		if err != nil {
			logger.Errorf("error checking image entry: %v", err)
			return nil
		}

		if len(exists) == 0 {
			j.logDelete("deleting unused thumbnail file: %s", filename)
			j.deleteFile(path)
		}

		return nil
	}); err != nil {
		return err
	}

	j.removeEmptyDirs(j.Paths.Generated.Thumbnails)

	return nil
}

// galleryCoverExt is the extension of a generated gallery cover file.
const galleryCoverExt = ".jpg"

// getGalleryCoverFileHash returns the hash that a generated gallery cover
// file is named for.
func (j *CleanGeneratedJob) getGalleryCoverFileHash(basename string) (string, error) {
	hash, found := strings.CutSuffix(basename, galleryCoverExt)
	if !found {
		return "", fmt.Errorf("not a %s file", galleryCoverExt)
	}

	// the hash is that of gallery.ContactSheetHash
	if len(hash) != sha256.Size*2 {
		return "", errors.New("not named for a hash")
	}

	if _, err := hex.DecodeString(hash); err != nil {
		return "", err
	}

	return strings.ToLower(hash), nil
}

// cleanGalleryCoverFiles deletes the generated covers of galleries that no
// longer exist, or no longer have a generated cover.
func (j *CleanGeneratedJob) cleanGalleryCoverFiles(ctx context.Context, progress *job.Progress) error {
	if job.IsCancelled(ctx) {
		return nil
	}

	logger.Infof("Cleaning gallery cover files")

	// a cover file is named for a hash of the ID of its gallery, so the
	// gallery can't be found from the file. The files that are in use are
	// worked out from the galleries instead.
	lister, ok := j.Repository.Gallery.(models.GalleryGeneratedCoverLister)
	if !ok {
		return errors.New("the galleries that have generated covers can't be listed")
	}

	var galleryIDs []int
	if err := j.Repository.WithReadTxn(ctx, func(ctx context.Context) error {
		var err error
		galleryIDs, err = lister.AllGeneratedCoverIDs(ctx)
		return err
	}); err != nil {
		return err
	}

	// a cover is only generated by the generate task, which doesn't run at
	// the same time as this one, so what is in use doesn't change
	inUse := make(map[string]struct{}, len(galleryIDs))
	for _, id := range galleryIDs {
		inUse[gallery.ContactSheetHash(id)] = struct{}{}
	}

	root := j.Paths.Generated.GalleryCovers

	if err := j.walkConcurrently(ctx, root, progress, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err = ctx.Err(); err != nil {
			return err
		}

		if info.IsDir() {
			if path == root {
				return nil
			}

			// ensure the directory is a hash prefix
			if _, err := j.getIntraFolderPrefix(info.Name()); err != nil {
				logger.Warnf("Ignoring unknown gallery cover directory: %s", path)
			}

			return nil
		}

		filename := info.Name()
		hash, err := j.getGalleryCoverFileHash(filename)
		if err != nil {
			logger.Warnf("Ignoring unknown gallery cover file: %s", filename)
			return nil
		}

		if _, found := inUse[hash]; !found {
			j.logDelete("deleting unused gallery cover file: %s", filename)
			j.deleteFile(path)
		}

		return nil
	}); err != nil {
		return err
	}

	j.removeEmptyDirs(root)

	return nil
}
