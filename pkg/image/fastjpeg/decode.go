// Package fastjpeg decodes ordinary JPEG images faster than image/jpeg does,
// giving exactly the same pixels.
//
// It only decodes well-formed colour images. Decode returns false for anything
// else, however slight the problem, and the caller is expected to use
// image/jpeg instead. That leaves image/jpeg to decide what to do about
// anything unusual, and keeps this small.
package fastjpeg

import (
	"image"
	"math"
	"math/bits"
	"sync"
)

const (
	markerSOF0  = 0xC0
	markerSOF1  = 0xC1
	markerSOF2  = 0xC2
	markerDHT   = 0xC4
	markerRST0  = 0xD0
	markerSOI   = 0xD8
	markerEOI   = 0xD9
	markerSOS   = 0xDA
	markerDQT   = 0xDB
	markerDRI   = 0xDD
	markerAPP0  = 0xE0
	markerAPP14 = 0xEE
	markerAPP15 = 0xEF
	markerCOM   = 0xFE
)

const nComponents = 3

// unzig maps from the zig-zag ordering to the natural ordering.
var unzig = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

// coeffs holds the coefficients of a block of a progressive image, in
// zig-zag order.
type coeffs [64]int16

type component struct {
	id   uint8
	h, v int
	tq   uint8

	pix    []uint8
	stride int

	// blocksX is the number of blocks in a row, including those that only
	// exist to fill the last MCU.
	blocksX int
	// visibleX and visibleY are the number of blocks that are at least partly
	// within the image. Only these are in a scan of a single component.
	visibleX, visibleY int

	scanned bool

	// For progressive images. Bit i of an entry of nonZero is set if
	// coefficient i of the block isn't zero.
	coeffs  []coeffs
	nonZero []uint64
}

// blocks returns the number of blocks of the component, including those that
// only exist to fill the last MCU of each row and column.
func (c *component) blocks(d *decoder) int {
	return c.blocksX * d.mcusY * c.v
}

type decoder struct {
	data  []byte
	pos   int
	state *progressiveState

	// img is set once the frame header has been read
	img          *image.YCbCr
	mcusX, mcusY int
	baseline     bool
	progressive  bool
	restart      int

	comp  [nComponents]component
	quant [4]*[64]int32
	huff  [2][4]*huffman
}

// Decode decodes a JPEG image. It returns false if image/jpeg must be used.
func Decode(data []byte) (*image.YCbCr, bool) {
	d := &decoder{data: data}
	defer d.release()
	return d.decode()
}

// progressiveState is what is only needed while a progressive image is being
// decoded. It takes more memory than the image itself, so it is reused.
type progressiveState struct {
	coeffs  []coeffs
	nonZero []uint64
}

var statePool = sync.Pool{
	New: func() any { return new(progressiveState) },
}

// maxPooledBlocks keeps the state for an exceptionally large image from being
// held on to. It is enough for 25 megapixels without chroma subsampling.
const maxPooledBlocks = 25_000_000 / 64 * nComponents

// allocate gives each component its part of a zeroed state.
func (d *decoder) allocate() {
	total := 0
	for i := range d.comp {
		total += d.comp[i].blocks(d)
	}

	d.state = statePool.Get().(*progressiveState)
	if cap(d.state.coeffs) < total {
		d.state.coeffs = make([]coeffs, total)
		d.state.nonZero = make([]uint64, total)
	} else {
		d.state.coeffs = d.state.coeffs[:total]
		d.state.nonZero = d.state.nonZero[:total]
		clear(d.state.coeffs)
		clear(d.state.nonZero)
	}

	from := 0
	for i := range d.comp {
		c := &d.comp[i]
		to := from + c.blocks(d)
		c.coeffs, c.nonZero = d.state.coeffs[from:to:to], d.state.nonZero[from:to:to]
		from = to
	}
}

func (d *decoder) release() {
	if d.state != nil && cap(d.state.coeffs) <= maxPooledBlocks {
		statePool.Put(d.state)
	}
	d.state = nil
}

func (d *decoder) decode() (*image.YCbCr, bool) {
	if len(d.data) < 2 || d.data[0] != 0xFF || d.data[1] != markerSOI {
		return nil, false
	}
	d.pos = 2

	for {
		marker, ok := d.nextMarker()
		if !ok {
			return nil, false
		}
		if marker == markerEOI {
			break
		}

		seg, ok := d.segment()
		if !ok {
			return nil, false
		}

		switch {
		case marker == markerSOF0 || marker == markerSOF1 || marker == markerSOF2:
			d.baseline = marker == markerSOF0
			d.progressive = marker == markerSOF2
			ok = d.startFrame(seg)
		case marker == markerDHT:
			ok = d.readHuffmanTables(seg)
		case marker == markerDQT:
			ok = d.readQuantTables(seg)
		case marker == markerDRI:
			ok = len(seg) == 2
			if ok {
				d.restart = int(seg[0])<<8 | int(seg[1])
			}
		case marker == markerSOS:
			ok = d.scan(seg)
		case marker == markerAPP14:
			// a transform of 0 means RGB
			ok = len(seg) < 12 || string(seg[:5]) != "Adobe" || seg[11] != 0
		case marker >= markerAPP0 && marker <= markerAPP15 || marker == markerCOM:
			// not needed
		default:
			ok = false
		}
		if !ok {
			return nil, false
		}
	}

	if d.img == nil {
		return nil, false
	}
	for i := range d.comp {
		c := &d.comp[i]
		if !c.scanned || d.quant[c.tq] == nil {
			return nil, false
		}
		if d.progressive {
			d.reconstruct(c)
		}
	}

	return d.img, true
}

// nextMarker reads a marker, which must be at the current position.
func (d *decoder) nextMarker() (byte, bool) {
	if d.pos >= len(d.data) || d.data[d.pos] != 0xFF {
		return 0, false
	}
	for d.pos < len(d.data) && d.data[d.pos] == 0xFF {
		d.pos++
	}
	if d.pos >= len(d.data) {
		return 0, false
	}
	d.pos++
	return d.data[d.pos-1], true
}

// segment reads the contents of a marker segment.
func (d *decoder) segment() ([]byte, bool) {
	if d.pos+2 > len(d.data) {
		return nil, false
	}
	n := int(d.data[d.pos])<<8 | int(d.data[d.pos+1])
	if n < 2 || d.pos+n > len(d.data) {
		return nil, false
	}
	seg := d.data[d.pos+2 : d.pos+n]
	d.pos += n
	return seg, true
}

func (d *decoder) readQuantTables(seg []byte) bool {
	for len(seg) > 0 {
		precision, tq := seg[0]>>4, seg[0]&0x0F
		seg = seg[1:]
		if tq > 3 || precision > 1 || len(seg) < 64*(1+int(precision)) {
			return false
		}

		table := new([64]int32)
		for i := range table {
			if precision == 0 {
				table[i] = int32(seg[i])
			} else {
				table[i] = int32(seg[2*i])<<8 | int32(seg[2*i+1])
			}
		}
		seg = seg[64*(1+int(precision)):]
		d.quant[tq] = table
	}
	return true
}

func (d *decoder) startFrame(seg []byte) bool {
	if d.img != nil || len(seg) != 6+3*nComponents || seg[0] != 8 || seg[5] != nComponents {
		return false
	}
	height := int(seg[1])<<8 | int(seg[2])
	width := int(seg[3])<<8 | int(seg[4])
	if width == 0 || height == 0 {
		return false
	}

	for i := range d.comp {
		c := &d.comp[i]
		s := seg[6+3*i:]
		c.id, c.h, c.v, c.tq = s[0], int(s[1]>>4), int(s[1]&0x0F), s[2]
		if c.h < 1 || c.h > 2 || c.v < 1 || c.v > 2 || c.tq > 3 {
			return false
		}
	}

	y, cb, cr := &d.comp[0], &d.comp[1], &d.comp[2]
	if y.id == cb.id || y.id == cr.id || cb.id == cr.id {
		return false
	}
	if y.id == 'R' && cb.id == 'G' && cr.id == 'B' {
		return false
	}
	if cb.h != cr.h || cb.v != cr.v || cb.h > y.h || cb.v > y.v {
		return false
	}

	var ratio image.YCbCrSubsampleRatio
	switch [2]int{y.h / cb.h, y.v / cb.v} {
	case [2]int{1, 1}:
		ratio = image.YCbCrSubsampleRatio444
	case [2]int{2, 1}:
		ratio = image.YCbCrSubsampleRatio422
	case [2]int{2, 2}:
		ratio = image.YCbCrSubsampleRatio420
	case [2]int{1, 2}:
		ratio = image.YCbCrSubsampleRatio440
	}

	d.mcusX = (width + 8*y.h - 1) / (8 * y.h)
	d.mcusY = (height + 8*y.v - 1) / (8 * y.v)

	img := image.NewYCbCr(image.Rect(0, 0, 8*y.h*d.mcusX, 8*y.v*d.mcusY), ratio)
	y.pix, y.stride = img.Y, img.YStride
	cb.pix, cb.stride = img.Cb, img.CStride
	cr.pix, cr.stride = img.Cr, img.CStride

	for i := range d.comp {
		c := &d.comp[i]
		c.blocksX = d.mcusX * c.h
		pixelsX, pixelsY := 8*y.h/c.h, 8*y.v/c.v
		c.visibleX = (width + pixelsX - 1) / pixelsX
		c.visibleY = (height + pixelsY - 1) / pixelsY
	}
	if d.progressive {
		d.allocate()
	}

	d.img = img.SubImage(image.Rect(0, 0, width, height)).(*image.YCbCr)
	return true
}

// scanComponent is a component of a scan, with the tables that it uses.
type scanComponent struct {
	*component
	dc, ac *huffman
	quant  *[64]int32
	lastDC int32
}

func (d *decoder) scan(seg []byte) bool {
	if d.img == nil || len(seg) < 1 {
		return false
	}
	n := int(seg[0])
	if n < 1 || n > nComponents || len(seg) != 4+2*n {
		return false
	}

	comps := make([]scanComponent, n)
	totalHV := 0
	for i := range comps {
		id, tables := seg[1+2*i], seg[2+2*i]
		for j := range d.comp {
			if d.comp[j].id == id {
				comps[i].component = &d.comp[j]
			}
		}
		if comps[i].component == nil {
			return false
		}
		for j := range i {
			if comps[i].component == comps[j].component {
				return false
			}
		}

		td, ta := tables>>4, tables&0x0F
		if td > 3 || ta > 3 || d.baseline && (td > 1 || ta > 1) {
			return false
		}
		comps[i].dc, comps[i].ac = d.huff[0][td], d.huff[1][ta]
		comps[i].quant = d.quant[comps[i].tq]
		totalHV += comps[i].h * comps[i].v
	}
	if totalHV > 10 {
		return false
	}

	// In a scan of a single component each MCU is one block, but image/jpeg
	// counts them differently.
	if n == 1 && d.restart > 0 && comps[0].h*comps[0].v != 1 {
		return false
	}

	r := bitReader{data: d.data, pos: d.pos}
	var ok bool
	if d.progressive {
		ok = d.scanProgressive(&r, comps, int(seg[1+2*n]), int(seg[2+2*n]), uint(seg[3+2*n]>>4), uint(seg[3+2*n]&0x0F))
	} else {
		ok = d.scanSequential(&r, comps)
	}
	if !ok || !r.finish() {
		return false
	}
	d.pos = r.pos
	return true
}

// forEachRun calls run for each run of n MCUs, which starts at MCU x of row y,
// and doesn't cross the end of a row or a restart interval. It calls reset
// between restart intervals.
func (d *decoder) forEachRun(r *bitReader, width, height int, run func(x, y, n int) bool, reset func() bool) bool {
	left := d.restart
	expected := byte(markerRST0)

	for y := range height {
		for x := 0; x < width; {
			if d.restart > 0 && left == 0 {
				if !reset() || !r.restart(expected) {
					return false
				}
				expected = markerRST0 | (expected+1)&7
				left = d.restart
			}

			n := width - x
			if d.restart > 0 {
				n = min(n, left)
				left -= n
			}
			if !run(x, y, n) {
				return false
			}
			x += n
		}
	}

	return true
}

// forEachBlock calls block for each block of a scan, in order. DC prediction
// starts again at each restart interval.
func (d *decoder) forEachBlock(r *bitReader, comps []scanComponent, block func(c *scanComponent, bx, by int) bool) bool {
	reset := func() bool {
		for i := range comps {
			comps[i].lastDC = 0
		}
		return true
	}

	if len(comps) == 1 {
		c := &comps[0]
		return d.forEachRun(r, c.visibleX, c.visibleY, func(x, y, n int) bool {
			for bx := x; bx < x+n; bx++ {
				if !block(c, bx, y) {
					return false
				}
			}
			return true
		}, reset)
	}

	return d.forEachRun(r, d.mcusX, d.mcusY, func(x, y, n int) bool {
		for mx := x; mx < x+n; mx++ {
			for i := range comps {
				c := &comps[i]
				for j := range c.h * c.v {
					if !block(c, mx*c.h+j%c.h, y*c.v+j/c.h) {
						return false
					}
				}
			}
		}
		return true
	}, reset)
}

func (d *decoder) scanSequential(r *bitReader, comps []scanComponent) bool {
	for i := range comps {
		c := &comps[i]
		if c.dc == nil || c.ac == nil || c.quant == nil || c.scanned {
			return false
		}
		c.scanned = true
	}

	var b block
	return d.forEachBlock(r, comps, func(c *scanComponent, bx, by int) bool {
		return r.sequentialBlock(c, &b, bx, by)
	})
}

func (d *decoder) scanProgressive(r *bitReader, comps []scanComponent, start, end int, ah, al uint) bool {
	if start > end || end > 63 || start == 0 && end != 0 || start != 0 && len(comps) != 1 || al > 13 || ah != 0 && ah != al+1 {
		return false
	}

	if start == 0 {
		return d.scanProgressiveDC(r, comps, ah, al)
	}

	c := &comps[0]
	if c.ac == nil {
		return false
	}

	// eobRun is the number of blocks that have nothing more in this band
	eobRun := 0
	ok := d.forEachRun(r, c.visibleX, c.visibleY, func(x, y, n int) bool {
		i := y*c.blocksX + x
		blocks, nonZero := c.coeffs[i:i+n], c.nonZero[i:i+n]
		var ok bool
		if ah == 0 {
			eobRun, ok = r.firstAC(c.ac, blocks, nonZero, start, end, al, eobRun)
		} else {
			eobRun, ok = r.refineAC(c.ac, blocks, nonZero, start, end, al, eobRun)
		}
		return ok
	}, func() bool { return eobRun == 0 })
	return ok && eobRun == 0
}

func (d *decoder) scanProgressiveDC(r *bitReader, comps []scanComponent, ah, al uint) bool {
	for i := range comps {
		c := &comps[i]
		if ah == 0 && c.dc == nil || ah != 0 && !c.scanned {
			return false
		}
		c.scanned = true
	}

	if ah != 0 {
		return d.forEachBlock(r, comps, func(c *scanComponent, bx, by int) bool {
			if r.n < 1 {
				r.fill()
			}
			if r.acc>>63 != 0 {
				c.coeffs[by*c.blocksX+bx][0] |= 1 << al
			}
			r.acc <<= 1
			r.n--
			return true
		})
	}

	return d.forEachBlock(r, comps, func(c *scanComponent, bx, by int) bool {
		if !r.dc(c) {
			return false
		}
		v := c.lastDC << al
		if v < math.MinInt16 || v > math.MaxInt16 {
			return false
		}
		c.coeffs[by*c.blocksX+bx][0] = int16(v)
		return true
	})
}

// reconstruct writes the pixels of a component of a progressive image.
func (d *decoder) reconstruct(c *component) {
	quant := d.quant[c.tq]
	var b block

	for by := range c.visibleY {
		row := by * c.blocksX
		blocks := c.coeffs[row : row+c.visibleX]
		nonZero := c.nonZero[row : row+c.visibleX]
		for bx := range blocks {
			dst := c.pix[8*(by*c.stride+bx):]
			from := &blocks[bx]
			// the DC coefficient isn't recorded in nonZero
			mask := nonZero[bx]
			dc := int32(from[0]) * quant[0]
			if mask == 0 {
				storeFlat(dst, c.stride, dc)
				continue
			}

			b[0] = dc
			rows := uint8(1)
			for m := mask; m != 0; m &= m - 1 {
				zig := bits.TrailingZeros64(m) & 63
				u := unzig[zig] & 63
				b[u] = int32(from[zig]) * quant[zig]
				rows |= 1 << (u >> 3)
			}
			idct(&b, rows, dst, c.stride)
			b = block{}
		}
	}
}
