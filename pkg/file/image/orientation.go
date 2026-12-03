package image

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
)

func adjustForOrientation(fs models.FS, path string, f *models.ImageFile) {
	isFlipped, err := areDimensionsFlipped(fs, path)
	if err != nil {
		logger.Warnf("Error determining image orientation for %s: %v", path, err)
		// isFlipped is false by default
	}

	if isFlipped {
		f.Width, f.Height = f.Height, f.Width
	}
}

// areDimensionsFlipped returns true if the image dimensions are flipped.
// This is determined by the EXIF orientation tag.
func areDimensionsFlipped(fs models.FS, path string) (bool, error) {
	r, err := fs.Open(path)
	if err != nil {
		return false, fmt.Errorf("reading image file %q: %w", path, err)
	}
	defer r.Close()

	o, err := readJPEGOrientation(r)
	if err != nil {
		return false, err
	}

	return isOrientationDimensionsFlipped(o), nil
}

const (
	jpegMarkerSOI  = 0xD8
	jpegMarkerEOI  = 0xD9
	jpegMarkerSOS  = 0xDA
	jpegMarkerAPP1 = 0xE1

	exifTagOrientation = 0x0112
	tiffTypeShort      = 3
)

var exifHeader = []byte("Exif\x00\x00")

// readJPEGOrientation returns the EXIF orientation value (1-8) of a JPEG image,
// or 0 if the image is not a JPEG or carries no orientation tag.
//
// Only the orientation tag in IFD0 is read. Malformed entries elsewhere in the
// EXIF data are ignored, matching how browsers apply orientation. Stricter
// parsers reject the whole EXIF block on a single bad tag, which leaves the
// stored dimensions disagreeing with what the browser renders.
func readJPEGOrientation(r io.Reader) (int, error) {
	br := bufio.NewReader(r)

	var soi [2]byte
	if _, err := io.ReadFull(br, soi[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, nil
		}
		return 0, err
	}
	if soi[0] != 0xFF || soi[1] != jpegMarkerSOI {
		// not a JPEG
		return 0, nil
	}

	for {
		marker, err := nextJPEGMarker(br)
		if err != nil {
			return 0, err
		}

		switch {
		case marker == jpegMarkerSOS || marker == jpegMarkerEOI:
			// reached image data without finding EXIF
			return 0, nil
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7):
			// standalone markers without a length
			continue
		}

		var lenBuf [2]byte
		if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
			return 0, fmt.Errorf("reading jpeg segment length: %w", err)
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:]))
		if segLen < 2 {
			return 0, fmt.Errorf("invalid jpeg segment length %d", segLen)
		}
		payloadLen := segLen - 2

		if marker != jpegMarkerAPP1 {
			if _, err := br.Discard(payloadLen); err != nil {
				return 0, fmt.Errorf("skipping jpeg segment: %w", err)
			}
			continue
		}

		payload := make([]byte, payloadLen)
		if _, err := io.ReadFull(br, payload); err != nil {
			return 0, fmt.Errorf("reading jpeg APP1 segment: %w", err)
		}

		// APP1 is also used for XMP; keep looking if this isn't EXIF
		if !bytes.HasPrefix(payload, exifHeader) {
			continue
		}

		return tiffOrientation(payload[len(exifHeader):]), nil
	}
}

// nextJPEGMarker reads up to and including the next marker byte, skipping any
// 0xFF fill bytes.
func nextJPEGMarker(br *bufio.Reader) (byte, error) {
	b, err := br.ReadByte()
	if err != nil {
		return 0, fmt.Errorf("reading jpeg marker: %w", err)
	}
	if b != 0xFF {
		return 0, fmt.Errorf("expected jpeg marker, got 0x%02X", b)
	}
	for b == 0xFF {
		if b, err = br.ReadByte(); err != nil {
			return 0, fmt.Errorf("reading jpeg marker: %w", err)
		}
	}
	return b, nil
}

// tiffOrientation returns the orientation tag value from IFD0 of the given
// TIFF-structured EXIF data, or 0 if it is absent or unreadable.
func tiffOrientation(data []byte) int {
	if len(data) < 8 {
		return 0
	}

	var order binary.ByteOrder
	switch string(data[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	if order.Uint16(data[2:4]) != 42 {
		return 0
	}

	ifd := int(order.Uint32(data[4:8]))
	if ifd < 8 || ifd+2 > len(data) {
		return 0
	}

	n := int(order.Uint16(data[ifd : ifd+2]))
	for i := 0; i < n; i++ {
		e := ifd + 2 + i*12
		if e+12 > len(data) {
			// truncated IFD; use what we could read
			break
		}

		if order.Uint16(data[e:e+2]) != exifTagOrientation {
			continue
		}
		if order.Uint16(data[e+2:e+4]) != tiffTypeShort || order.Uint32(data[e+4:e+8]) < 1 {
			return 0
		}

		v := int(order.Uint16(data[e+8 : e+10]))
		if v < 1 || v > 8 {
			return 0
		}
		return v
	}

	return 0
}

// isOrientationDimensionsFlipped returns true if the image orientation is flipped based on the input orientation EXIF value.
// From https://sirv.com/help/articles/rotate-photos-to-be-upright/
// 1 = 0 degrees: the correct orientation, no adjustment is required.
// 2 = 0 degrees, mirrored: image has been flipped back-to-front.
// 3 = 180 degrees: image is upside down.
// 4 = 180 degrees, mirrored: image has been flipped back-to-front and is upside down.
// 5 = 90 degrees: image has been flipped back-to-front and is on its side.
// 6 = 90 degrees, mirrored: image is on its side.
// 7 = 270 degrees: image has been flipped back-to-front and is on its far side.
// 8 = 270 degrees, mirrored: image is on its far side.
func isOrientationDimensionsFlipped(o int) bool {
	switch o {
	case 5, 6, 7, 8:
		return true
	default:
		return false
	}
}
