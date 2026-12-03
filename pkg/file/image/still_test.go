package image

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	goimage "image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/models"
)

func encodeTestJPEG(t *testing.T, width, height int) []byte {
	t.Helper()

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, goimage.NewRGBA(goimage.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// withOrientation adds an EXIF segment with the orientation to a JPEG.
func withOrientation(data []byte, orientation int) []byte {
	tiff := buildTIFF(binary.BigEndian, []ifdEntry{
		{tag: exifTagOrientation, typ: tiffTypeShort, count: 1, value: uint32(orientation)},
	})

	// after the start of image marker
	ret := append([]byte{}, data[:2]...)
	ret = append(ret, exifSegment(tiff)...)
	return append(ret, data[2:]...)
}

func encodeTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()

	var buf bytes.Buffer
	if err := png.Encode(&buf, goimage.NewRGBA(goimage.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pngChunk(chunkType string, data []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(data)))
	buf.WriteString(chunkType)
	buf.Write(data)

	crc := crc32.NewIEEE()
	crc.Write([]byte(chunkType))
	crc.Write(data)
	_ = binary.Write(&buf, binary.BigEndian, crc.Sum32())

	return buf.Bytes()
}

// insertPNGChunk adds a chunk to a PNG, after its header chunk.
func insertPNGChunk(data []byte, chunk []byte) []byte {
	// the signature, then the 13 byte header chunk
	const headerEnd = 8 + 4 + 4 + 13 + 4

	ret := append([]byte{}, data[:headerEnd]...)
	ret = append(ret, chunk...)
	return append(ret, data[headerEnd:]...)
}

func TestDecorateStill(t *testing.T) {
	jpegData := encodeTestJPEG(t, 40, 20)
	pngData := encodeTestPNG(t, 30, 10)

	// the animation control chunk of an animated PNG: the number of frames
	// and the number of times to loop
	animatedPNG := insertPNGChunk(pngData, pngChunk("acTL", make([]byte, 8)))
	// other chunks before the image data don't matter, however large
	pngWithText := insertPNGChunk(pngData, pngChunk("tEXt", bytes.Repeat([]byte("x"), 100000)))

	for _, tc := range []struct {
		name string
		data []byte

		still  bool
		format string
		width  int
		height int
	}{
		{name: "jpeg", data: jpegData, still: true, format: "mjpeg", width: 40, height: 20},
		{name: "jpeg upside down", data: withOrientation(jpegData, 3), still: true, format: "mjpeg", width: 40, height: 20},
		// the dimensions are those of the image as it is displayed
		{name: "jpeg rotated", data: withOrientation(jpegData, 6), still: true, format: "mjpeg", width: 20, height: 40},
		{name: "jpeg transposed", data: withOrientation(jpegData, 5), still: true, format: "mjpeg", width: 20, height: 40},
		{name: "png", data: pngData, still: true, format: "png", width: 30, height: 10},
		{name: "png with large chunk", data: pngWithText, still: true, format: "png", width: 30, height: 10},

		// these are left to ffprobe
		{name: "animated png", data: animatedPNG},
		{name: "gif", data: []byte("GIF89a\x04\x00\x03\x00\x00\x00\x00;")},
		{name: "webp", data: []byte("RIFF\x00\x00\x00\x00WEBPVP8 ")},
		{name: "empty", data: nil},
		{name: "too short", data: jpegData[:2]},
		{name: "truncated jpeg", data: jpegData[:20]},
		{name: "jpeg without image", data: []byte{0xFF, 0xD8, 0xFF, 0xD9, 0, 0, 0, 0, 0, 0}},
		{name: "truncated png", data: pngData[:20]},
		{name: "png without image data", data: pngData[:8+4+4+13+4]},
		{name: "png with zero width", data: func() []byte {
			d := append([]byte{}, pngData...)
			copy(d[16:20], []byte{0, 0, 0, 0})
			return d
		}()},
		{name: "text", data: []byte("this is not an image at all")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "image")
			if err := os.WriteFile(path, tc.data, 0644); err != nil {
				t.Fatal(err)
			}

			base := &models.BaseFile{Path: path}
			got, still := decorateStill(&file.OsFS{}, base)

			if still != tc.still {
				t.Fatalf("still: got %v, want %v", still, tc.still)
			}

			if !still {
				if got != nil {
					t.Errorf("expected no image file, got %v", got)
				}
				return
			}

			if got.BaseFile != base {
				t.Errorf("expected the image file to be for the file")
			}

			if got.Format != tc.format || got.Width != tc.width || got.Height != tc.height {
				t.Errorf("got %s %dx%d, want %s %dx%d", got.Format, got.Width, got.Height, tc.format, tc.width, tc.height)
			}
		})
	}
}

func TestDecorateStillMissingFile(t *testing.T) {
	_, still := decorateStill(&file.OsFS{}, &models.BaseFile{Path: filepath.Join(t.TempDir(), "missing.jpg")})
	if still {
		t.Error("expected a file that can't be opened to be left to ffprobe")
	}
}

// TestDecorateUsesStill checks that the decorator doesn't need ffprobe for a
// still image: there is none to run here.
func TestDecorateUsesStill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.jpg")
	if err := os.WriteFile(path, withOrientation(encodeTestJPEG(t, 40, 20), 8), 0644); err != nil {
		t.Fatal(err)
	}

	d := &Decorator{}
	got, err := d.Decorate(t.Context(), &file.OsFS{}, &models.BaseFile{Path: path})
	if err != nil {
		t.Fatal(err)
	}

	imageFile, ok := got.(*models.ImageFile)
	if !ok {
		t.Fatalf("expected an image file, got %T", got)
	}

	if imageFile.Format != "mjpeg" || imageFile.Width != 20 || imageFile.Height != 40 {
		t.Errorf("got %s %dx%d, want mjpeg 20x40", imageFile.Format, imageFile.Width, imageFile.Height)
	}
}
