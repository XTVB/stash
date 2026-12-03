package image

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"image/jpeg"
	"io"

	"github.com/stashapp/stash/pkg/models"
)

// The names that ffprobe gives the codecs of JPEG and PNG images, which are
// what is stored as the format of an image file.
const (
	formatJPEG = "mjpeg"
	formatPNG  = "png"
)

var (
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
	pngMagic  = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
)

// decorateStill returns the image file for f if it is a JPEG or a PNG that
// isn't animated, by reading the header of the file. It returns false for
// anything else, and for a file that it can't read, which must be probed with
// ffprobe instead.
//
// ffprobe is run as a separate process for each file, which takes far longer
// than everything else that a scan does for a new image. JPEG and PNG are
// most of the images in a typical library, and neither needs it: there is one
// way to interpret them, and their dimensions are at the start of the file.
// The result is what ffprobe gives for these files.
func decorateStill(fs models.FS, f models.File) (*models.ImageFile, bool) {
	base := f.Base()

	r, err := fs.Open(base.Path)
	if err != nil {
		return nil, false
	}
	defer r.Close()

	br := bufio.NewReader(r)

	magic, err := br.Peek(len(pngMagic))
	if err != nil {
		return nil, false
	}

	var (
		format        string
		width, height int
	)

	switch {
	case bytes.HasPrefix(magic, jpegMagic):
		// this fails for the kinds of JPEG that ffprobe gives a different
		// codec for, such as lossless JPEG and JPEG-LS
		config, err := jpeg.DecodeConfig(br)
		if err != nil {
			return nil, false
		}

		format, width, height = formatJPEG, config.Width, config.Height
	case bytes.Equal(magic, pngMagic):
		var ok bool
		width, height, ok = stillPNGSize(br)
		if !ok {
			return nil, false
		}

		format = formatPNG
	default:
		return nil, false
	}

	if width <= 0 || height <= 0 {
		return nil, false
	}

	ret := &models.ImageFile{
		BaseFile: base,
		Format:   format,
		Width:    width,
		Height:   height,
	}

	// only a JPEG has an orientation that is read
	if format == formatJPEG {
		adjustForOrientation(fs, base.Path, ret)
	}

	return ret, true
}

// stillPNGSize returns the dimensions of a PNG image. It returns false if the
// image is animated, or is not well-formed.
func stillPNGSize(r *bufio.Reader) (width int, height int, ok bool) {
	if _, err := r.Discard(len(pngMagic)); err != nil {
		return 0, 0, false
	}

	// a PNG is a series of chunks. Each has a four byte length, a four byte
	// type, that many bytes of data, and a four byte checksum.
	var header [8]byte
	nextChunk := func() (length uint32, chunkType string, ok bool) {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return 0, "", false
		}

		return binary.BigEndian.Uint32(header[:4]), string(header[4:]), true
	}

	skip := func(length uint32) bool {
		// the data, and the checksum
		n := int64(length) + 4
		discarded, err := io.CopyN(io.Discard, r, n)
		return err == nil && discarded == n
	}

	// the first chunk holds the dimensions
	length, chunkType, ok := nextChunk()
	if !ok || chunkType != "IHDR" || length < 8 {
		return 0, 0, false
	}

	var size [8]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return 0, 0, false
	}

	w := binary.BigEndian.Uint32(size[:4])
	h := binary.BigEndian.Uint32(size[4:])
	if w > 1<<30 || h > 1<<30 {
		return 0, 0, false
	}

	if !skip(length - 8) {
		return 0, 0, false
	}

	// an animated PNG has an animation control chunk, which comes before
	// the image data
	for {
		length, chunkType, ok := nextChunk()
		if !ok {
			return 0, 0, false
		}

		switch chunkType {
		case "acTL":
			return 0, 0, false
		case "IDAT":
			return int(w), int(h), true
		}

		if !skip(length) {
			return 0, 0, false
		}
	}
}
