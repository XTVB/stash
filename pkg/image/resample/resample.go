// Package resample scales down decoded JPEG images without converting them
// from YCbCr. Each plane is resized directly from its stored resolution, on
// the calling goroutine, so that many images can be processed at once.
package resample

// #cgo CFLAGS: -O3
// #include "scale.h"
import "C"

import (
	"image"
	"math"
)

// weights holds the filter of each output sample along one axis. Output i is
// the weighted average of the source samples from start[i], using
// coeffs[offset[i]:offset[i+1]], divided by sum[i].
type weights struct {
	start  []int32
	offset []int32
	coeffs []int32
	sum    []int32
}

func (w *weights) len() int {
	return len(w.start)
}

// end returns one more than the last source sample that is used.
func (w *weights) end() int {
	ret := int32(0)
	for i, start := range w.start {
		ret = max(ret, start+w.offset[i+1]-w.offset[i])
	}
	return int(ret)
}

// subsampling returns the number of luma samples for each chroma sample along
// each axis, and false if the ratio isn't supported.
func subsampling(r image.YCbCrSubsampleRatio) (x, y int, ok bool) {
	switch r {
	case image.YCbCrSubsampleRatio444:
		return 1, 1, true
	case image.YCbCrSubsampleRatio422:
		return 2, 1, true
	case image.YCbCrSubsampleRatio420:
		return 2, 2, true
	case image.YCbCrSubsampleRatio440:
		return 1, 2, true
	default:
		return 0, 0, false
	}
}

// scalePlane resizes a plane horizontally and then vertically. If shift isn't
// 0 then each sum of the weights must be 1<<shift, and the weighted averages
// are rounded. Otherwise they are truncated.
func scalePlane(src []uint8, srcStride, srcH int, dst []uint8, dstStride int, wx, wy *weights, shift int) {
	dw := wx.len()
	tmp := make([]uint8, dw*srcH)
	acc := make([]int32, dw)

	// C doesn't check bounds, so check here that the last samples exist
	_ = src[(srcH-1)*srcStride+wx.end()-1]
	_ = tmp[wy.end()*dw-1]
	_ = dst[(wy.len()-1)*dstStride+dw-1]

	C.scale_rows((*C.uint8_t)(&src[0]), C.int(srcStride), C.int(srcH), (*C.uint8_t)(&tmp[0]), C.int(dw),
		(*C.int32_t)(&wx.start[0]), (*C.int32_t)(&wx.offset[0]), (*C.int32_t)(&wx.coeffs[0]), (*C.int32_t)(&wx.sum[0]), C.int(shift))
	C.scale_columns((*C.uint8_t)(&tmp[0]), (*C.uint8_t)(&dst[0]), C.int(dstStride), C.int(dw), C.int(wy.len()), (*C.int32_t)(&acc[0]),
		(*C.int32_t)(&wy.start[0]), (*C.int32_t)(&wy.offset[0]), (*C.int32_t)(&wy.coeffs[0]), (*C.int32_t)(&wy.sum[0]), C.int(shift))
}

// bilinearWeights returns the weights that github.com/nfnt/resize uses for a
// bilinear resize of n samples to out. If sub is more than 1 then the source
// is a chroma plane, that nfnt/resize would first have scaled up by repeating
// each sample sub times: the weights of the repeats are added together, which
// gives the same totals from the original samples.
func bilinearWeights(n, out, sub int) *weights {
	const taps = 2

	scale := float64(n) / float64(out)
	filterLength := taps * int(math.Max(math.Ceil(scale), 1))
	filterFactor := math.Min(1./scale, 1)

	w := &weights{offset: []int32{0}}
	for i := 0; i < out; i++ {
		interp := scale*(float64(i)+0.5) - 0.5
		start := int(interp) - filterLength/2 + 1
		interp -= float64(start)

		first := -1
		base := len(w.coeffs)
		var sum int32
		for j := 0; j < filterLength; j++ {
			d := math.Abs((interp - float64(j)) * filterFactor)
			if d > 1 {
				continue
			}
			c := int32((1 - d) * 256)
			if c == 0 {
				continue
			}

			// samples outside of the image take the value at its edge
			s := min(max(start+j, 0), n-1) / sub
			if first == -1 {
				first = s
			}
			for base+s-first >= len(w.coeffs) {
				w.coeffs = append(w.coeffs, 0)
			}
			w.coeffs[base+s-first] += c
			sum += c
		}

		w.start = append(w.start, int32(first))
		w.offset = append(w.offset, int32(len(w.coeffs)))
		w.sum = append(w.sum, sum)
	}

	return w
}

// Bilinear resizes an image to the given dimensions. The result is identical
// to that of resize.Resize with resize.Bilinear, from github.com/nfnt/resize,
// which perceptual hashes are computed from. It returns false if the
// image isn't one that it can resize.
func Bilinear(img *image.YCbCr, width, height int) (*image.YCbCr, bool) {
	subX, subY, ok := subsampling(img.SubsampleRatio)
	b := img.Rect
	if !ok || b.Min != (image.Point{}) || b.Empty() {
		return nil, false
	}

	ret := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio444)

	wx := bilinearWeights(b.Dx(), width, 1)
	wy := bilinearWeights(b.Dy(), height, 1)
	scalePlane(img.Y, img.YStride, b.Dy(), ret.Y, ret.YStride, wx, wy, 0)

	wx = bilinearWeights(b.Dx(), width, subX)
	wy = bilinearWeights(b.Dy(), height, subY)
	chromaH := (b.Dy() + subY - 1) / subY
	scalePlane(img.Cb, img.CStride, chromaH, ret.Cb, ret.CStride, wx, wy, 0)
	scalePlane(img.Cr, img.CStride, chromaH, ret.Cr, ret.CStride, wx, wy, 0)

	return ret, true
}

func lanczos3(x float64) float64 {
	x = math.Abs(x)
	if x >= 3 {
		return 0
	}
	if x < 1e-8 {
		return 1
	}
	x *= math.Pi
	return 3 * math.Sin(x) * math.Sin(x/3) / (x * x)
}

// lanczosShift is the number of fractional bits in the weights of a Lanczos
// resize. The sum of the weights is exactly 1<<lanczosShift.
const lanczosShift = 14

// lanczosWeights returns the weights of a Lanczos resize to out samples, where
// each covers scale samples of a source that has n. If flip is true then the
// result is reversed. extent is the length of the image in source samples,
// which isn't a whole number if the last one is only partly within it.
func lanczosWeights(n, out int, scale, extent float64, flip bool) *weights {
	const one = 1 << lanczosShift

	support := 3 * math.Max(scale, 1)
	filterFactor := 1 / math.Max(scale, 1)

	var values []float64
	w := &weights{offset: []int32{0}}
	for i := 0; i < out; i++ {
		centre := scale*(float64(i)+0.5) - 0.5
		if flip {
			centre = extent - scale*(float64(i)+0.5) - 0.5
		}
		lo := int(math.Ceil(centre - support))
		hi := int(math.Floor(centre + support))

		values = values[:0]
		var total float64
		for j := lo; j <= hi; j++ {
			v := lanczos3((float64(j) - centre) * filterFactor)
			values = append(values, v)
			total += v
		}

		first := min(max(lo, 0), n-1)
		last := min(max(hi, 0), n-1)
		base := len(w.coeffs)
		w.coeffs = append(w.coeffs, make([]int32, last-first+1)...)
		var sum int32
		for j := lo; j <= hi; j++ {
			c := int32(math.Round(one * values[j-lo] / total))
			w.coeffs[base+min(max(j, 0), n-1)-first] += c
			sum += c
		}
		// make up for the rounding of each weight at the centre, where it
		// matters the least
		w.coeffs[base+min(max(int(math.Round(centre)), 0), n-1)-first] += one - sum

		w.start = append(w.start, int32(first))
		w.offset = append(w.offset, int32(len(w.coeffs)))
		w.sum = append(w.sum, one)
	}

	return w
}

// minResidual is how much is left for the Lanczos filter to scale down by, at
// the least, after averaging blocks of samples. Averaging is far cheaper, and
// with this much left the result is all but the same (SSIM of 0.999).
const minResidual = 1.5

// boxShrink averages each k by k block of a plane. Samples that don't fill a
// block at the right and bottom edges are averaged with those there are.
func boxShrink(src []uint8, stride, w, h, k int) ([]uint8, int, int) {
	dw, dh := (w+k-1)/k, (h+k-1)/k
	dst := make([]uint8, dw*dh)
	sums := make([]uint32, w)

	// C doesn't check bounds
	_ = src[(h-1)*stride+w-1]
	C.box_shrink((*C.uint8_t)(&src[0]), C.int(stride), C.int(w), C.int(h), (*C.uint8_t)(&dst[0]), C.int(k), (*C.uint32_t)(&sums[0]))

	return dst, dw, dh
}

// lanczosScaler resizes planes of the same dimensions.
type lanczosScaler struct {
	w, h, shrink int
	wx, wy       *weights
}

// newLanczosScaler returns a scaler for a plane that has a sample for each
// subX by subY pixels of an image that is width by height. The result is
// likewise for each dstSub by dstSub pixels of one scaled down by scaleX and
// scaleY.
func newLanczosScaler(width, height, subX, subY int, scaleX, scaleY float64, dstSub int, o transform) lanczosScaler {
	w, h := (width+subX-1)/subX, (height+subY-1)/subY
	dw := (int(math.Round(float64(width)/scaleX)) + dstSub - 1) / dstSub
	dh := (int(math.Round(float64(height)/scaleY)) + dstSub - 1) / dstSub
	scaleX *= float64(dstSub) / float64(subX)
	scaleY *= float64(dstSub) / float64(subY)

	k := max(int(math.Min(scaleX, scaleY)/minResidual), 1)
	return lanczosScaler{
		w: w, h: h, shrink: k,
		wx: lanczosWeights((w+k-1)/k, dw, scaleX/float64(k), float64(width)/float64(subX*k), o.flipX),
		wy: lanczosWeights((h+k-1)/k, dh, scaleY/float64(k), float64(height)/float64(subY*k), o.flipY),
	}
}

func (s lanczosScaler) scale(src []uint8, stride int, dst []uint8, dstStride int) {
	h := s.h
	if s.shrink > 1 {
		src, stride, h = boxShrink(src, stride, s.w, s.h, s.shrink)
	}
	scalePlane(src, stride, h, dst, dstStride, s.wx, s.wy, lanczosShift)
}

// transform is how to turn an image as it is stored into how it is displayed:
// it is flipped, and then its rows become its columns.
type transform struct {
	flipX, flipY, transpose bool
}

// orientations holds the transform for each EXIF orientation. 0 is none.
var orientations = [9]transform{
	2: {flipX: true},
	3: {flipX: true, flipY: true},
	4: {flipY: true},
	5: {transpose: true},
	6: {flipY: true, transpose: true},
	7: {flipX: true, flipY: true, transpose: true},
	8: {flipX: true, transpose: true},
}

// transpose makes the rows of a plane its columns.
func transpose(src []uint8, stride int, dst []uint8, dstStride, dstW, dstH int) {
	for y := range dstH {
		row := dst[y*dstStride:][:dstW]
		for x := range row {
			row[x] = src[x*stride+y]
		}
	}
}

// Lanczos resizes an image to the given dimensions, and then applies its EXIF
// orientation, which swaps the dimensions if it is 5 or more. It returns an
// image with 4:2:0 chroma subsampling, as is stored in a JPEG, or false if the
// image isn't one that it can resize.
func Lanczos(img *image.YCbCr, width, height, orientation int) (*image.YCbCr, bool) {
	subX, subY, ok := subsampling(img.SubsampleRatio)
	b := img.Rect
	if !ok || b.Min != (image.Point{}) || b.Empty() || orientation < 0 || orientation >= len(orientations) {
		return nil, false
	}
	o := orientations[orientation]

	ret := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)

	scaleX := float64(b.Dx()) / float64(width)
	scaleY := float64(b.Dy()) / float64(height)
	newLanczosScaler(b.Dx(), b.Dy(), 1, 1, scaleX, scaleY, 1, o).scale(img.Y, img.YStride, ret.Y, ret.YStride)

	chroma := newLanczosScaler(b.Dx(), b.Dy(), subX, subY, scaleX, scaleY, 2, o)
	chroma.scale(img.Cb, img.CStride, ret.Cb, ret.CStride)
	chroma.scale(img.Cr, img.CStride, ret.Cr, ret.CStride)

	if !o.transpose {
		return ret, true
	}

	turned := image.NewYCbCr(image.Rect(0, 0, height, width), image.YCbCrSubsampleRatio420)
	transpose(ret.Y, ret.YStride, turned.Y, turned.YStride, height, width)
	transpose(ret.Cb, ret.CStride, turned.Cb, turned.CStride, (height+1)/2, (width+1)/2)
	transpose(ret.Cr, ret.CStride, turned.Cr, turned.CStride, (height+1)/2, (width+1)/2)
	return turned, true
}
