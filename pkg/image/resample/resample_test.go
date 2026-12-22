package resample

import (
	"fmt"
	"image"
	"math/rand"
	"testing"

	"github.com/nfnt/resize"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ratios = []image.YCbCrSubsampleRatio{
	image.YCbCrSubsampleRatio444,
	image.YCbCrSubsampleRatio422,
	image.YCbCrSubsampleRatio420,
	image.YCbCrSubsampleRatio440,
}

func randomImage(w, h int, ratio image.YCbCrSubsampleRatio) *image.YCbCr {
	r := rand.New(rand.NewSource(int64(w*h) + int64(ratio)))
	img := image.NewYCbCr(image.Rect(0, 0, w, h), ratio)
	for _, plane := range [][]uint8{img.Y, img.Cb, img.Cr} {
		_, _ = r.Read(plane)
	}
	return img
}

// Stored phashes were computed from what nfnt/resize gives, so every pixel
// must be the same.
func TestBilinearMatchesNfnt(t *testing.T) {
	sizes := [][2]int{{1, 1}, {3, 200}, {63, 65}, {64, 64}, {64, 301}, {65, 63}, {127, 129}, {500, 333}, {641, 427}, {1001, 1503}}

	for _, ratio := range ratios {
		for _, size := range sizes {
			t.Run(fmt.Sprintf("%v %dx%d", ratio, size[0], size[1]), func(t *testing.T) {
				img := randomImage(size[0], size[1], ratio)

				got, ok := Bilinear(img, 64, 64)
				require.True(t, ok)

				want := resize.Resize(64, 64, img, resize.Bilinear).(*image.YCbCr)
				for y := 0; y < 64; y++ {
					for x := 0; x < 64; x++ {
						if got.YCbCrAt(x, y) != want.YCbCrAt(x, y) {
							t.Fatalf("pixel %d,%d: got %v, want %v", x, y, got.YCbCrAt(x, y), want.YCbCrAt(x, y))
						}
					}
				}
			})
		}
	}
}

func TestUnsupported(t *testing.T) {
	_, ok := Bilinear(randomImage(100, 100, image.YCbCrSubsampleRatio410), 64, 64)
	assert.False(t, ok)
	_, ok = Lanczos(randomImage(100, 100, image.YCbCrSubsampleRatio411), 64, 64, 1)
	assert.False(t, ok)
	_, ok = Lanczos(&image.YCbCr{}, 64, 64, 1)
	assert.False(t, ok)
}

// A flat image must stay exactly flat, up to and including its edges.
func TestLanczosFlat(t *testing.T) {
	sizes := [][4]int{{641, 641, 640, 640}, {1001, 1503, 426, 640}, {5000, 3, 640, 1}, {3, 5000, 1, 640}, {2561, 1281, 640, 320}}

	for _, ratio := range ratios {
		for _, s := range sizes {
			img := image.NewYCbCr(image.Rect(0, 0, s[0], s[1]), ratio)
			for i := range img.Y {
				img.Y[i] = 255
			}
			for i := range img.Cb {
				img.Cb[i], img.Cr[i] = 17, 201
			}

			got, ok := Lanczos(img, s[2], s[3], 1)
			require.True(t, ok)
			require.Equal(t, image.Rect(0, 0, s[2], s[3]), got.Rect)
			for y := 0; y < s[3]; y++ {
				for x := 0; x < s[2]; x++ {
					c := got.YCbCrAt(x, y)
					if c.Y != 255 || c.Cb != 17 || c.Cr != 201 {
						t.Fatalf("%v %v: pixel %d,%d is %v", ratio, s, x, y, c)
					}
				}
			}
		}
	}
}

// The planes must stay aligned with one another, and not be shifted.
func TestLanczosGradient(t *testing.T) {
	const srcSize, dstSize = 2048, 512

	for _, ratio := range ratios {
		img := image.NewYCbCr(image.Rect(0, 0, srcSize, srcSize), ratio)
		subX, subY, _ := subsampling(ratio)
		value := func(pos float64) float64 { return pos * 256 / srcSize }
		for y := 0; y < srcSize; y++ {
			for x := 0; x < srcSize; x++ {
				img.Y[img.YOffset(x, y)] = uint8(value(float64(x)))
				cx, cy := x/subX*subX, y/subY*subY
				img.Cb[img.COffset(x, y)] = uint8(value(float64(cx)))
				img.Cr[img.COffset(x, y)] = uint8(value(float64(cy)))
			}
		}

		got, ok := Lanczos(img, dstSize, dstSize, 1)
		require.True(t, ok)
		for i := 16; i < dstSize-16; i++ {
			c := got.YCbCrAt(i, i)
			want := value(float64(i) * srcSize / dstSize)
			assert.InDelta(t, want, c.Y, 1.5)
			assert.InDelta(t, want, c.Cb, 1.5)
			assert.InDelta(t, want, c.Cr, 1.5)
		}
	}
}

func TestBoxShrink(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, k := range []int{2, 3, 4} {
		for _, size := range [][2]int{{1, 1}, {2, 2}, {7, 5}, {8, 6}, {9, 8}, {8, 9}} {
			w, h := size[0], size[1]
			stride := w + 3
			src := make([]uint8, stride*h)
			_, _ = r.Read(src)

			got, dw, dh := boxShrink(src, stride, w, h, k)
			require.Equal(t, (w+k-1)/k, dw)
			require.Equal(t, (h+k-1)/k, dh)
			for y := 0; y < dh; y++ {
				for x := 0; x < dw; x++ {
					sum, n := 0, 0
					for sy := y * k; sy < min((y+1)*k, h); sy++ {
						for sx := x * k; sx < min((x+1)*k, w); sx++ {
							sum += int(src[sy*stride+sx])
							n++
						}
					}
					require.Equal(t, uint8((sum+n/2)/n), got[y*dw+x], "k=%d %dx%d at %d,%d", k, w, h, x, y)
				}
			}
		}
	}
}

// Applying an orientation must be the same as resizing an image that was
// stored the right way up. The sizes are odd, as that is when the chroma
// samples of a flipped image don't line up with those of the original.
func TestLanczosOrientation(t *testing.T) {
	const w, h = 301, 211

	// where the pixel of the displayed image at x, y is stored
	stored := map[int]func(x, y int) (int, int){
		0: func(x, y int) (int, int) { return x, y },
		1: func(x, y int) (int, int) { return x, y },
		2: func(x, y int) (int, int) { return w - 1 - x, y },
		3: func(x, y int) (int, int) { return w - 1 - x, h - 1 - y },
		4: func(x, y int) (int, int) { return x, h - 1 - y },
		5: func(x, y int) (int, int) { return y, x },
		6: func(x, y int) (int, int) { return y, h - 1 - x },
		7: func(x, y int) (int, int) { return w - 1 - y, h - 1 - x },
		8: func(x, y int) (int, int) { return w - 1 - y, x },
	}

	// The two passes are the other way around if the image is turned, which
	// makes a difference to noise that is clipped between them. Avoid that.
	img := randomImage(w, h, image.YCbCrSubsampleRatio444)
	for _, plane := range [][]uint8{img.Y, img.Cb, img.Cr} {
		for i, v := range plane {
			plane[i] = 80 + v/4
		}
	}

	for orientation, from := range stored {
		for _, size := range [][2]int{{251, 176}, {250, 175}} {
			dw, dh := w, h
			tw, th := size[0], size[1]
			if orientation >= 5 {
				dw, dh = h, w
				tw, th = th, tw
			}
			upright := image.NewYCbCr(image.Rect(0, 0, dw, dh), image.YCbCrSubsampleRatio444)
			for y := range dh {
				for x := range dw {
					sx, sy := from(x, y)
					c := img.YCbCrAt(sx, sy)
					i := upright.YOffset(x, y)
					upright.Y[i], upright.Cb[i], upright.Cr[i] = c.Y, c.Cb, c.Cr
				}
			}

			want, ok := Lanczos(upright, tw, th, 1)
			require.True(t, ok)
			got, ok := Lanczos(img, size[0], size[1], orientation)
			require.True(t, ok)
			require.Equal(t, want.Rect, got.Rect)
			for y := range th {
				for x := range tw {
					g, w := got.YCbCrAt(x, y), want.YCbCrAt(x, y)
					// each of the two passes rounds
					require.InDelta(t, w.Y, g.Y, 2, "orientation %d at %d,%d", orientation, x, y)
					require.InDelta(t, w.Cb, g.Cb, 2, "orientation %d at %d,%d", orientation, x, y)
					require.InDelta(t, w.Cr, g.Cr, 2, "orientation %d at %d,%d", orientation, x, y)
				}
			}
		}
	}

	_, ok := Lanczos(img, 100, 70, 9)
	assert.False(t, ok)
}
