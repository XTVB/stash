package image

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"sync"

	"github.com/stashapp/stash/pkg/file"
	fileimage "github.com/stashapp/stash/pkg/file/image"
	"github.com/stashapp/stash/pkg/image/fastjpeg"
	"github.com/stashapp/stash/pkg/models"
)

// Source is the contents of an image file. The file is read, and decoded, at
// most once, so that what is generated from an image can share the work.
type Source struct {
	File models.File

	// Data returns the contents of the file.
	Data func() ([]byte, error)
	// Decode returns the decoded image, without its orientation applied. The
	// error is image.ErrFormat if there is no built-in decoder for the format.
	Decode func() (image.Image, error)
}

func NewSource(f models.File) *Source {
	data := sync.OnceValues(func() ([]byte, error) { return readFile(f) })

	return &Source{
		File: f,
		Data: data,
		Decode: sync.OnceValues(func() (image.Image, error) {
			data, err := data()
			if err != nil {
				return nil, err
			}
			return decode(data)
		}),
	}
}

func decode(data []byte) (image.Image, error) {
	if img, ok := fastjpeg.Decode(data); ok {
		return img, nil
	}

	// decode from memory: the JPEG decoder reads a file 4KB at a time
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

func readFile(f models.File) ([]byte, error) {
	r, err := f.Base().Open(&file.OsFS{})
	if err != nil {
		return nil, err
	}
	defer r.Close()

	var buf bytes.Buffer
	if size := f.Base().Size; size > 0 {
		// reading needs some spare capacity to find the end of the file
		buf.Grow(int(size) + bytes.MinRead)
	}
	if _, err := io.Copy(&buf, r); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// maxInProcessPixels is the size of the largest image to decode for a
// thumbnail. vips doesn't need to hold all of a larger one in memory.
const maxInProcessPixels = 100_000_000

// largeJPEG returns the decoded image, and its EXIF orientation, if it is an
// ordinary colour JPEG that doesn't already fit within maxSize. It returns
// false for anything else, without decoding it if possible.
func (s *Source) largeJPEG(maxSize int) (img *image.YCbCr, orientation int, ok bool) {
	data, err := s.Data()
	if err != nil {
		return nil, 0, false
	}

	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.ColorModel != color.YCbCrModel ||
		config.Width*config.Height > maxInProcessPixels || max(config.Width, config.Height) <= maxSize {
		return nil, 0, false
	}

	orientation, err = fileimage.ReadJPEGOrientation(bytes.NewReader(data))
	if err != nil {
		return nil, 0, false
	}

	decoded, err := s.Decode()
	if err != nil {
		return nil, 0, false
	}

	img, ok = decoded.(*image.YCbCr)
	return img, orientation, ok
}
