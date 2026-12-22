package imagephash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"

	"github.com/corona10/goimagehash"
	"github.com/stashapp/stash/pkg/ffmpeg"
	"github.com/stashapp/stash/pkg/ffmpeg/transcoder"
	stashimage "github.com/stashapp/stash/pkg/image"
	"github.com/stashapp/stash/pkg/image/resample"
	"github.com/stashapp/stash/pkg/models"
)

// Generate computes a perceptual hash for an image file.
func Generate(encoder *ffmpeg.FFMpeg, imageFile *models.ImageFile) (*uint64, error) {
	return GenerateFromSource(encoder, stashimage.NewSource(imageFile))
}

// GenerateFromSource computes a perceptual hash for an image that may already
// have been read or decoded.
func GenerateFromSource(encoder *ffmpeg.FFMpeg, src *stashimage.Source) (*uint64, error) {
	img, err := loadImage(encoder, src)
	if err != nil {
		return nil, fmt.Errorf("loading image: %w", err)
	}

	hash, err := goimagehash.PerceptionHash(shrink(img))
	if err != nil {
		return nil, fmt.Errorf("computing phash from image: %w", err)
	}

	hashValue := hash.GetHash()
	return &hashValue, nil
}

// hashSize is the width and height that PerceptionHash resizes an image to.
const hashSize = 64

// shrink does the resize that PerceptionHash otherwise does itself, giving the
// same pixels, and so the same hash, for less work. It leaves an image that it
// can't resize for PerceptionHash.
func shrink(img image.Image) image.Image {
	if ycbcr, ok := img.(*image.YCbCr); ok {
		if small, ok := resample.Bilinear(ycbcr, hashSize, hashSize); ok {
			return small
		}
	}

	return img
}

// loadImage decodes an image.
// Where Go has no built-in decoder for a specific format, ffmpeg is used to convert to BMP first.
func loadImage(encoder *ffmpeg.FFMpeg, src *stashimage.Source) (image.Image, error) {
	// try to load with Go's built-in decoders first for better performance
	img, err := src.Decode()
	if errors.Is(err, image.ErrFormat) {
		// try ffmpeg as a fallback for unsupported formats
		// ffmpeg cannot read files inside zips
		if src.File.Base().ZipFileID != nil {
			return nil, fmt.Errorf("ffmpeg fallback unsupported for images in zip files")
		}
		return loadImageFFmpeg(encoder, src.File.Base().Path)
	}

	if err != nil {
		return nil, fmt.Errorf("decoding image: %w", err)
	}

	return img, nil
}

// loadImageFFmpeg uses ffmpeg to convert an image to BMP and then decodes it.
func loadImageFFmpeg(encoder *ffmpeg.FFMpeg, path string) (image.Image, error) {
	options := transcoder.ScreenshotOptions{
		OutputPath: "-",
		OutputType: transcoder.ScreenshotOutputTypeBMP,
	}

	args := transcoder.ScreenshotTime(path, 0, options)
	data, err := encoder.GenerateOutput(context.Background(), args, nil)
	if err != nil {
		return nil, fmt.Errorf("converting image with ffmpeg: %w", err)
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decoding ffmpeg output: %w", err)
	}

	return img, nil
}
