package manager

import (
	"context"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/fsutil"
	"github.com/stashapp/stash/pkg/models"
)

// fileClassifier decides whether a path is treated as a video, an image or a
// zip file, from a snapshot of the configuration taken when it was created.
//
// Reading the configuration means unmarshalling the stash paths and copying
// the extension lists. A scan classifies every file several times over, so it
// takes a snapshot instead of reading it for every file.
type fileClassifier struct {
	vidExt []string
	imgExt []string
	zipExt []string

	stashPaths                 config.StashConfigs
	createImageClipsFromVideos bool
}

func newFileClassifier(c *config.Config) *fileClassifier {
	return &fileClassifier{
		vidExt:                     c.GetVideoExtensions(),
		imgExt:                     c.GetImageExtensions(),
		zipExt:                     c.GetGalleryExtensions(),
		stashPaths:                 c.GetStashPaths(),
		createImageClipsFromVideos: c.IsCreateImageClipsFromVideos(),
	}
}

// videosAsImageClips returns true if videos in the path's library are used as
// image clips rather than as scenes.
func (c *fileClassifier) videosAsImageClips(pathname string) bool {
	if !c.createImageClipsFromVideos {
		return false
	}

	stash := c.stashPaths.GetStashFromDirPath(pathname)
	return stash != nil && stash.ExcludeVideo
}

func (c *fileClassifier) useAsVideo(pathname string) bool {
	if c.videosAsImageClips(pathname) {
		return false
	}

	return fsutil.MatchExtension(pathname, c.vidExt)
}

func (c *fileClassifier) useAsImage(pathname string) bool {
	if fsutil.MatchExtension(pathname, c.imgExt) {
		return true
	}

	return c.videosAsImageClips(pathname) && fsutil.MatchExtension(pathname, c.vidExt)
}

func (c *fileClassifier) isZip(pathname string) bool {
	return fsutil.MatchExtension(pathname, c.zipExt)
}

func (c *fileClassifier) videoFileFilter(ctx context.Context, f models.File) bool {
	return c.useAsVideo(f.Base().Path)
}

func (c *fileClassifier) imageFileFilter(ctx context.Context, f models.File) bool {
	return c.useAsImage(f.Base().Path)
}

func (c *fileClassifier) galleryFileFilter(ctx context.Context, f models.File) bool {
	return c.isZip(f.Base().Basename)
}
