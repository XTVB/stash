package fastjpeg

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// diff returns how what Decode gave is different to what image/jpeg gives,
// within the bounds of the image.
func diff(got *image.YCbCr, data []byte) string {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Sprintf("image/jpeg failed: %v", err)
	}
	want, ok := img.(*image.YCbCr)
	if !ok {
		return fmt.Sprintf("image/jpeg gave %T", img)
	}
	if got.Rect != want.Rect || got.SubsampleRatio != want.SubsampleRatio {
		return fmt.Sprintf("got %v %v, want %v %v", got.Rect, got.SubsampleRatio, want.Rect, want.SubsampleRatio)
	}
	for y := range want.Rect.Dy() {
		for x := range want.Rect.Dx() {
			if g, w := got.YCbCrAt(x, y), want.YCbCrAt(x, y); g != w {
				return fmt.Sprintf("pixel %d,%d: got %v, want %v", x, y, g, w)
			}
		}
	}
	return ""
}

func testFiles(t testing.TB) map[string][]byte {
	paths, err := filepath.Glob("testdata/*.jpeg")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	ret := make(map[string][]byte)
	for _, path := range paths {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		ret[filepath.Base(path)] = data
	}
	return ret
}

func TestDecodeFiles(t *testing.T) {
	for name, data := range testFiles(t) {
		t.Run(name, func(t *testing.T) {
			// these aren't for this decoder
			other := strings.Contains(name, "cmyk") || strings.Contains(name, "rgb") || strings.Contains(name, "gray")

			img, ok := Decode(data)
			require.Equal(t, !other, ok)
			if ok {
				assert.Empty(t, diff(img, data))
			}

			_, ok = Decode(data[:len(data)/2])
			assert.False(t, ok, "truncated")
			_, ok = Decode(data[:len(data)-2])
			assert.False(t, ok, "no end of image")
		})
	}
}

// Noise at every quality uses the longest codes and the largest coefficients.
func TestDecodeEncoded(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, size := range [][2]int{{1, 1}, {8, 8}, {16, 17}, {33, 15}, {200, 131}} {
		for _, quality := range []int{1, 30, 75, 100} {
			for _, noise := range []int{0, 20, 256} {
				img := image.NewRGBA(image.Rect(0, 0, size[0], size[1]))
				for i := range img.Pix {
					img.Pix[i] = uint8(i / 40)
					if noise > 0 {
						img.Pix[i] += uint8(r.Intn(noise))
					}
				}
				var buf bytes.Buffer
				require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}))

				got, ok := Decode(buf.Bytes())
				require.True(t, ok)
				require.Empty(t, diff(got, buf.Bytes()), "%v quality %d noise %d", size, quality, noise)
			}
		}
	}
}

// Whatever is wrong with an image, Decode must either refuse it or give what
// image/jpeg does.
func TestDecodeDamaged(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for name, data := range testFiles(t) {
		for range 150 {
			damaged := bytes.Clone(data)
			for range 1 + r.Intn(3) {
				damaged[r.Intn(len(damaged))] = uint8(r.Intn(256))
			}
			if config, err := jpeg.DecodeConfig(bytes.NewReader(damaged)); err == nil && config.Width*config.Height > 1_000_000 {
				continue // slow to compare
			}
			if img, ok := Decode(damaged); ok {
				require.Empty(t, diff(img, damaged), name)
			}
		}
	}
}

func FuzzDecode(f *testing.F) {
	for _, data := range testFiles(f) {
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		config, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err == nil && config.Width*config.Height > 1_000_000 {
			t.Skip()
		}
		if img, ok := Decode(data); ok {
			if d := diff(img, data); d != "" {
				t.Fatal(d)
			}
		}
	})
}
