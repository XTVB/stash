package image

import (
	"bytes"
	"encoding/binary"
	"testing"
)

type ifdEntry struct {
	tag, typ uint16
	count    uint32
	value    uint32
}

func buildTIFF(order binary.ByteOrder, entries []ifdEntry) []byte {
	var b bytes.Buffer
	if order == binary.LittleEndian {
		b.WriteString("II")
	} else {
		b.WriteString("MM")
	}
	_ = binary.Write(&b, order, uint16(42))
	_ = binary.Write(&b, order, uint32(8))
	_ = binary.Write(&b, order, uint16(len(entries)))
	for _, e := range entries {
		_ = binary.Write(&b, order, e.tag)
		_ = binary.Write(&b, order, e.typ)
		_ = binary.Write(&b, order, e.count)
		if e.typ == tiffTypeShort && e.count == 1 {
			// SHORT values are left-justified in the value field
			_ = binary.Write(&b, order, uint16(e.value))
			_ = binary.Write(&b, order, uint16(0))
		} else {
			_ = binary.Write(&b, order, e.value)
		}
	}
	_ = binary.Write(&b, order, uint32(0))
	return b.Bytes()
}

func segment(marker byte, payload []byte) []byte {
	out := []byte{0xFF, marker, 0, 0}
	binary.BigEndian.PutUint16(out[2:], uint16(len(payload)+2))
	return append(out, payload...)
}

func buildJPEG(segments ...[]byte) []byte {
	out := []byte{0xFF, jpegMarkerSOI}
	for _, s := range segments {
		out = append(out, s...)
	}
	// start of scan followed by junk image data
	out = append(out, segment(jpegMarkerSOS, []byte{1, 2, 3})...)
	return append(out, 0xAB, 0xCD, 0xFF, jpegMarkerEOI)
}

func exifSegment(tiff []byte) []byte {
	return segment(jpegMarkerAPP1, append(append([]byte{}, exifHeader...), tiff...))
}

func TestReadJPEGOrientation(t *testing.T) {
	orient := func(v uint32) ifdEntry { return ifdEntry{exifTagOrientation, tiffTypeShort, 1, v} }
	jfif := segment(0xE0, []byte("JFIF\x00\x01\x01\x01\x00\x48\x00\x48\x00\x00"))

	tests := []struct {
		name string
		data []byte
		want int
	}{
		{
			name: "little endian rotate 90",
			data: buildJPEG(jfif, exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{orient(6)}))),
			want: 6,
		},
		{
			name: "big endian rotate 270",
			data: buildJPEG(exifSegment(buildTIFF(binary.BigEndian, []ifdEntry{orient(8)}))),
			want: 8,
		},
		{
			// entry with invalid format 0 / zero count, which strict parsers reject outright
			name: "malformed entry after orientation",
			data: buildJPEG(exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{
				orient(6),
				{0x011A, 0, 0, 0},
				{0x0128, tiffTypeShort, 1, 2},
			}))),
			want: 6,
		},
		{
			name: "malformed entry before orientation",
			data: buildJPEG(exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{
				{0x011A, 0, 0, 0},
				orient(5),
			}))),
			want: 5,
		},
		{
			name: "XMP APP1 before EXIF",
			data: buildJPEG(
				segment(jpegMarkerAPP1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta/>")),
				exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{orient(6)})),
			),
			want: 6,
		},
		{
			name: "no orientation tag",
			data: buildJPEG(exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{{0x0128, tiffTypeShort, 1, 2}}))),
			want: 0,
		},
		{
			name: "no exif",
			data: buildJPEG(jfif),
			want: 0,
		},
		{
			name: "out of range orientation",
			data: buildJPEG(exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{orient(42)}))),
			want: 0,
		},
		{
			name: "truncated IFD",
			data: buildJPEG(exifSegment(buildTIFF(binary.LittleEndian, []ifdEntry{orient(6)})[:14])),
			want: 0,
		},
		{
			name: "not a jpeg",
			data: []byte("\x89PNG\r\n\x1a\n"),
			want: 0,
		},
		{
			name: "empty",
			data: nil,
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readJPEGOrientation(bytes.NewReader(tt.data))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}
