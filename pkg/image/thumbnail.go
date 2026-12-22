package image

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/stashapp/stash/pkg/ffmpeg"
	"github.com/stashapp/stash/pkg/ffmpeg/transcoder"
	"github.com/stashapp/stash/pkg/fsutil"
	"github.com/stashapp/stash/pkg/image/resample"
	"github.com/stashapp/stash/pkg/models"
)

const ffmpegImageQuality = 5

var vipsPath string
var once sync.Once

// ErrNotSupportedForThumbnail is returned if the image format is not supported for thumbnail generation
var ErrNotSupportedForThumbnail = errors.New("unsupported image format for thumbnail")

type ThumbnailEncoder struct {
	FFMpeg             *ffmpeg.FFMpeg
	FFProbe            *ffmpeg.FFProbe
	ClipPreviewOptions ClipPreviewOptions
	vips               *vipsEncoder
}

type ClipPreviewOptions struct {
	InputArgs  []string
	OutputArgs []string
	Preset     string
}

func GetVipsPath() string {
	once.Do(func() {
		vipsPath, _ = exec.LookPath("vips")
	})
	return vipsPath
}

func NewThumbnailEncoder(ffmpegEncoder *ffmpeg.FFMpeg, ffProbe *ffmpeg.FFProbe, clipPreviewOptions ClipPreviewOptions) ThumbnailEncoder {
	ret := ThumbnailEncoder{
		FFMpeg:             ffmpegEncoder,
		FFProbe:            ffProbe,
		ClipPreviewOptions: clipPreviewOptions,
	}

	vipsPath := GetVipsPath()
	if vipsPath != "" {
		vipsEncoder := vipsEncoder(vipsPath)
		ret.vips = &vipsEncoder
	}

	return ret
}

// GetThumbnail returns the thumbnail image of the provided image resized to
// the provided max size. It resizes based on the largest X/Y direction.
// It returns nil and an error if an error occurs reading, decoding or encoding
// the image, or if the image is not suitable for thumbnails.
func (e *ThumbnailEncoder) GetThumbnail(f models.File, maxSize int) ([]byte, error) {
	return e.GetSourceThumbnail(NewSource(f), maxSize)
}

// GetSourceThumbnail is GetThumbnail for an image that may already have been
// read or decoded.
func (e *ThumbnailEncoder) GetSourceThumbnail(src *Source, maxSize int) ([]byte, error) {
	f := src.File

	// Video-backed image clips can be large, so avoid buffering the whole file.
	if _, ok := f.(*models.VideoFile); ok {
		return e.ffmpegImageThumbnailPath(f.Base().Path, maxSize)
	}

	data, err := src.Data()
	if err != nil {
		return nil, err
	}

	format := ""
	if imageFile, ok := f.(*models.ImageFile); ok {
		format = imageFile.Format
		animated := imageFile.Format == formatGif

		// #2266 - if image is webp, then determine if it is animated
		if format == formatWebP {
			animated = isWebPAnimated(data)
		}

		// #2266 - don't generate a thumbnail for animated images
		if animated {
			return nil, fmt.Errorf("%w: %s", ErrNotSupportedForThumbnail, format)
		}

		// AVIF cannot be read from stdin, must use file path
		// AVIF in zip files is not supported
		// Note: No Windows check needed here since we use file path, not stdin
		if format == "avif" {
			if f.Base().ZipFileID != nil {
				return nil, fmt.Errorf("%w: AVIF in zip file", ErrNotSupportedForThumbnail)
			}
			if e.vips != nil {
				return e.vips.ImageThumbnailPath(f.Base().Path, maxSize)
			}
			return e.ffmpegImageThumbnailPath(f.Base().Path, maxSize)
		}
	}

	// Most images are ordinary JPEGs. Starting a process for each takes longer
	// than making the thumbnail does, so make it here.
	if thumb, ok := jpegThumbnail(src, maxSize); ok {
		return thumb, nil
	}

	buf := bytes.NewBuffer(data)

	// vips has issues loading files from stdin on Windows
	if e.vips != nil {
		if runtime.GOOS == "windows" && f.Base().ZipFileID == nil {
			return e.vips.ImageThumbnailPath(f.Base().Path, maxSize)
		}
		if runtime.GOOS != "windows" {
			return e.vips.ImageThumbnail(buf, maxSize)
		}
	}
	return e.ffmpegImageThumbnail(buf, maxSize)
}

// jpegThumbnailQuality is the same as is used for vips.
const jpegThumbnailQuality = 70

// jpegThumbnail makes a thumbnail in this process, on this goroutine. It
// returns false for an image that must be left to vips or ffmpeg: one that
// isn't an ordinary JPEG, that is damaged, or that already fits within maxSize.
//
// As with vips and ffmpeg, any colour profile is dropped without being
// applied.
func jpegThumbnail(src *Source, maxSize int) ([]byte, bool) {
	img, orientation, ok := src.largeJPEG(maxSize)
	if !ok {
		return nil, false
	}

	w, h := img.Rect.Dx(), img.Rect.Dy()
	scale := float64(maxSize) / float64(max(w, h))
	thumb, ok := resample.Lanczos(img,
		max(int(math.Round(float64(w)*scale)), 1),
		max(int(math.Round(float64(h)*scale)), 1),
		orientation,
	)
	if !ok {
		return nil, false
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: jpegThumbnailQuality}); err != nil {
		return nil, false
	}

	return buf.Bytes(), true
}

// GetPreview returns the preview clip of the provided image clip resized to
// the provided max size. It resizes based on the largest X/Y direction.
// It is hardcoded to 30 seconds maximum right now
func (e *ThumbnailEncoder) GetPreview(inPath string, outPath string, maxSize int) error {
	fileData, err := e.FFProbe.NewVideoFile(inPath)
	if err != nil {
		return err
	}
	if fileData.Width <= maxSize {
		maxSize = fileData.Width
	}
	clipDuration := fileData.VideoStreamDuration
	if clipDuration > 30.0 {
		clipDuration = 30.0
	}
	return e.getClipPreview(inPath, outPath, maxSize, clipDuration, fileData.FrameRate)
}

func (e *ThumbnailEncoder) ffmpegImageThumbnail(image *bytes.Buffer, maxSize int) ([]byte, error) {
	options := transcoder.ImageThumbnailOptions{
		OutputFormat:  ffmpeg.ImageFormatJpeg,
		OutputPath:    "-",
		MaxDimensions: maxSize,
		Quality:       ffmpegImageQuality,
	}

	args := transcoder.ImageThumbnail("-", options)

	return e.FFMpeg.GenerateOutput(context.TODO(), args, image)
}

// ffmpegImageThumbnailPath generates a thumbnail from a file path (used for AVIF which can't be piped)
func (e *ThumbnailEncoder) ffmpegImageThumbnailPath(inputPath string, maxSize int) ([]byte, error) {
	options := transcoder.ImageThumbnailOptions{
		OutputFormat:  ffmpeg.ImageFormatJpeg,
		OutputPath:    "-",
		MaxDimensions: maxSize,
		Quality:       ffmpegImageQuality,
	}

	args := transcoder.ImageThumbnail(inputPath, options)

	return e.FFMpeg.GenerateOutput(context.TODO(), args, nil)
}

func (e *ThumbnailEncoder) getClipPreview(inPath string, outPath string, maxSize int, clipDuration float64, frameRate float64) error {
	var thumbFilter ffmpeg.VideoFilter
	thumbFilter = thumbFilter.ScaleMaxSize(maxSize)

	var thumbArgs ffmpeg.Args
	thumbArgs = thumbArgs.VideoFilter(thumbFilter)

	o := e.ClipPreviewOptions

	thumbArgs = append(thumbArgs,
		"-pix_fmt", "yuv420p",
		"-preset", o.Preset,
		"-crf", "25",
		"-threads", "4",
		"-strict", "-2",
		"-f", "webm",
	)

	if frameRate <= 0.01 {
		thumbArgs = append(thumbArgs, "-vsync", "2")
	}

	thumbOptions := transcoder.TranscodeOptions{
		OutputPath: outPath,
		StartTime:  0,
		Duration:   clipDuration,

		XError:   true,
		SlowSeek: false,

		VideoCodec: ffmpeg.VideoCodecVP9,
		VideoArgs:  thumbArgs,

		ExtraInputArgs:  o.InputArgs,
		ExtraOutputArgs: o.OutputArgs,
	}

	if err := fsutil.EnsureDirAll(filepath.Dir(outPath)); err != nil {
		return err
	}
	args := transcoder.Transcode(inPath, thumbOptions)
	return e.FFMpeg.Generate(context.TODO(), args)
}
