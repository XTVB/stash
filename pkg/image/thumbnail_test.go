package image

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func colourImage(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 100, 255})
		}
	}
	return img
}

// withOrientation adds an EXIF segment holding only an orientation.
func withOrientation(data []byte, orientation byte) []byte {
	exif := []byte("\xFF\xE1\x00\x22Exif\x00\x00MM\x00\x2A\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00")
	exif = append(exif, orientation, 0, 0, 0, 0, 0, 0)
	return append(append(append([]byte{}, data[:2]...), exif...), data[2:]...)
}

func testSource(t *testing.T, data []byte) *Source {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.jpg")
	require.NoError(t, os.WriteFile(path, data, 0600))
	return NewSource(&models.ImageFile{BaseFile: &models.BaseFile{Path: path, Size: int64(len(data))}})
}

func TestJPEGThumbnail(t *testing.T) {
	landscape := encodeJPEG(t, colourImage(1501, 1000))

	tests := []struct {
		name string
		data []byte
		want image.Point // zero if it must be left to vips or ffmpeg
	}{
		{"landscape", landscape, image.Pt(640, 426)},
		{"portrait", encodeJPEG(t, colourImage(1000, 1501)), image.Pt(426, 640)},
		{"very thin", encodeJPEG(t, colourImage(3000, 2)), image.Pt(640, 1)},
		{"upright orientation", withOrientation(landscape, 1), image.Pt(640, 426)},
		{"flipped", withOrientation(landscape, 3), image.Pt(640, 426)},
		{"rotated", withOrientation(landscape, 6), image.Pt(426, 640)},
		{"already small", encodeJPEG(t, colourImage(640, 400)), image.Point{}},
		{"greyscale", encodeJPEG(t, image.NewGray(image.Rect(0, 0, 1000, 1000))), image.Point{}},
		{"truncated", landscape[:len(landscape)/2], image.Point{}},
		{"not a jpeg", []byte("not a jpeg"), image.Point{}},
		{"empty", nil, image.Point{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			thumb, ok := jpegThumbnail(testSource(t, tt.data), 640)
			require.Equal(t, tt.want != image.Point{}, ok)
			if !ok {
				return
			}

			img, err := jpeg.Decode(bytes.NewReader(thumb))
			require.NoError(t, err)
			assert.Equal(t, tt.want, img.Bounds().Size())
		})
	}
}

// What shares a source must not each read the file.
func TestSourceReadsOnce(t *testing.T) {
	src := testSource(t, encodeJPEG(t, colourImage(1000, 1000)))
	first, err := src.Decode()
	require.NoError(t, err)

	require.NoError(t, os.Remove(src.File.Base().Path))

	again, err := src.Decode()
	require.NoError(t, err)
	assert.Same(t, first, again)
	_, ok := jpegThumbnail(src, 640)
	assert.True(t, ok)
}
