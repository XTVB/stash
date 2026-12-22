package manager

import (
	"context"
	"fmt"
	"runtime"

	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/image"
	"github.com/stashapp/stash/pkg/models"
)

// GenerateImageTask generates the thumbnail and the phash of an image file,
// reading and decoding it once for both.
type GenerateImageTask struct {
	Thumbnail *GenerateImageThumbnailTask
	Phash     *GenerateImagePhashTask
}

func (t *GenerateImageTask) GetDescription() string {
	return fmt.Sprintf("Generating thumbnail and phash for %s", t.Phash.File.Path)
}

func (t *GenerateImageTask) Start(ctx context.Context) {
	source := image.NewSource(t.Phash.File)
	t.Thumbnail.start(source)
	t.Phash.start(ctx, source)
}

// imageParallelism returns the number of image files to generate for at once.
// Each uses a single thread, unlike the ffmpeg processes that the automatic
// number of parallel tasks allows for, so automatic here uses all but two of
// the CPUs. The last two add little, and are left for serving requests.
func imageParallelism(c *config.Config) int {
	if n := c.GetParallelTasks(); n > 0 {
		return n
	}

	return max(runtime.NumCPU()-2, c.GetParallelTasksWithAutoDetection())
}

// isImageFileTask returns true if the task is limited by imageParallelism.
func isImageFileTask(t Task) bool {
	switch t := t.(type) {
	case *GenerateImageTask, *GenerateImagePhashTask:
		return true
	case *GenerateImageThumbnailTask:
		// the image may be a video, which needs ffmpeg
		_, ok := t.Image.Files.Primary().(*models.ImageFile)
		return ok
	default:
		return false
	}
}
