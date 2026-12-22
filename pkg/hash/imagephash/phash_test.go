package imagephash

import (
	"image"
	"math/rand"
	"testing"

	"github.com/corona10/goimagehash"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The hash must be the one that goimagehash computes from the full image, as
// the hashes that are already stored were.
func TestShrinkKeepsHash(t *testing.T) {
	for seed := int64(0); seed < 20; seed++ {
		r := rand.New(rand.NewSource(seed))
		img := image.NewYCbCr(image.Rect(0, 0, 100+r.Intn(900), 100+r.Intn(900)), image.YCbCrSubsampleRatio420)
		_, _ = r.Read(img.Y)
		_, _ = r.Read(img.Cb)
		_, _ = r.Read(img.Cr)

		small := shrink(img)
		require.Equal(t, image.Pt(hashSize, hashSize), small.Bounds().Size())

		want, err := goimagehash.PerceptionHash(img)
		require.NoError(t, err)
		got, err := goimagehash.PerceptionHash(small)
		require.NoError(t, err)
		assert.Equal(t, want.GetHash(), got.GetHash())
	}
}

func TestShrinkLeavesOthers(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 100, 100))
	assert.Same(t, img, shrink(img))
}
