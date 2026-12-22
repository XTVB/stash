package fastjpeg

import (
	"encoding/binary"
	"math/bits"
)

// lutBits is the length of the longest code that is found by a single lookup.
const lutBits = 10

type huffman struct {
	// lut is indexed by the next lutBits bits. Each entry is the value in the
	// high byte and the length of its code in the low byte, or 0 if the code
	// is longer than lutBits.
	lut [1 << lutBits]uint16

	// limit[n] is one more than the largest code of n bits, or of fewer when
	// extended to n bits, shifted to be the high bits of 16
	limit [17]uint32
	// offset[n] added to a code of n bits gives the index of its value
	offset [17]int32
	vals   [256]uint8
}

func (d *decoder) readHuffmanTables(seg []byte) bool {
	for len(seg) > 0 {
		if len(seg) < 17 {
			return false
		}
		class, id := seg[0]>>4, seg[0]&0x0F
		if class > 1 || id > 3 || d.baseline && id > 1 {
			return false
		}
		counts := seg[1:17]
		total := 0
		for _, n := range counts {
			total += int(n)
		}
		if total == 0 || total > 256 || len(seg) < 17+total {
			return false
		}

		h := new(huffman)
		copy(h.vals[:], seg[17:17+total])
		seg = seg[17+total:]

		code, index := uint32(0), 0
		for i, n := range counts {
			length := i + 1
			h.offset[length] = int32(index) - int32(code)
			for range n {
				if code >= 1<<length {
					return false
				}
				if length <= lutBits {
					entry := uint16(h.vals[index])<<8 | uint16(length)
					first := code << (lutBits - length)
					for j := range uint32(1) << (lutBits - length) {
						h.lut[first+j] = entry
					}
				}
				code++
				index++
			}
			h.limit[length] = code << (16 - length)
			code <<= 1
		}
		d.huff[class][id] = h
	}
	return true
}

// long finds a code of more than lutBits bits. It returns a length of 0 if
// there is no such code.
func (h *huffman) long(acc uint64) (value uint8, length uint) {
	next := uint32(acc >> 48)
	for n := uint(lutBits + 1); n <= 16; n++ {
		if next < h.limit[n] {
			return h.vals[uint8(int32(next>>(16-n))+h.offset[n])], n
		}
	}
	return 0, 0
}

// bitReader reads the bits of entropy coded data.
//
// The next bits are the high bits of acc, of which n have been read from data.
// Those below are 0. At a marker no more are added, and n goes below 0 if bits
// that don't exist are used. That is only checked for by finish and restart,
// so the data that comes from them must be harmless until then.
type bitReader struct {
	data []byte
	pos  int
	acc  uint64
	n    int
}

func (r *bitReader) fill() {
	r.acc, r.n, r.pos = fill(r.data, r.acc, r.n, r.pos)
}

// fill adds bits until there are more than 56, or there is a marker.
func fill(data []byte, acc uint64, n, pos int) (uint64, int, int) {
	if n < 0 {
		return acc, n, pos
	}

	if pos+8 <= len(data) {
		next := binary.BigEndian.Uint64(data[pos:])
		// this is only 0 if no byte is 0xFF
		if ((next&0x7F7F7F7F7F7F7F7F)+0x0101010101010101)&next&0x8080808080808080 == 0 {
			count := (64 - n) >> 3
			if count > 0 {
				acc |= next >> (64 - 8*uint(count)) << (64 - 8*uint(count)) >> uint(n)
			}
			return acc, n + 8*count, pos + count
		}
	}

	for n <= 56 && pos < len(data) {
		b := data[pos]
		if b == 0xFF {
			if pos+1 >= len(data) || data[pos+1] != 0 {
				break
			}
			pos++
		}
		pos++
		acc |= uint64(b) << 56 >> uint(n)
		n += 8
	}
	return acc, n, pos
}

// finish returns true if all of the data up to the next marker was used, and
// no more than that.
func (r *bitReader) finish() bool {
	r.fill()
	return r.n >= 0 && r.n < 8
}

func (r *bitReader) restart(marker byte) bool {
	if !r.finish() || r.pos+2 > len(r.data) || r.data[r.pos] != 0xFF || r.data[r.pos+1] != marker {
		return false
	}
	r.pos += 2
	r.acc, r.n = 0, 0
	return true
}

// extend returns the value held by the high size bits of acc, where size is
// from 1 to 15.
func extend(acc uint64, size uint) int32 {
	v := int32(acc >> 1 >> (63 - size))
	// values whose first bit is 0 are negative
	return v + (int32(acc>>63)-1)&(1-int32(1)<<size)
}

// dc reads the difference of a DC coefficient, and adds it to c.lastDC.
func (r *bitReader) dc(c *scanComponent) bool {
	if r.n < 32 {
		r.fill()
	}
	entry := c.dc.lut[r.acc>>(64-lutBits)]
	size, length := uint8(entry>>8), uint(entry&0xFF)
	if length == 0 {
		if size, length = c.dc.long(r.acc); length == 0 {
			return false
		}
	}
	r.acc <<= length
	r.n -= int(length)

	if size > 15 {
		return false
	}
	if size > 0 {
		c.lastDC += extend(r.acc, uint(size))
		r.acc <<= size
		r.n -= int(size)
	}
	return true
}

// sequentialBlock decodes a block of a sequential image, and writes its
// pixels. b must be zero, and is left so.
func (r *bitReader) sequentialBlock(c *scanComponent, b *block, bx, by int) bool {
	if !r.dc(c) {
		return false
	}

	quant, ac := c.quant, c.ac
	data, acc, n, pos := r.data, r.acc, r.n, r.pos
	dst := c.pix[8*(by*c.stride+bx):]
	dc := c.lastDC * quant[0]
	b[0] = dc

	rows := uint8(1)
	flat := true
	for zig := 1; zig < 64; zig++ {
		if n < 32 {
			acc, n, pos = fill(data, acc, n, pos)
		}
		entry := ac.lut[acc>>(64-lutBits)]
		value, length := uint8(entry>>8), uint(entry&0xFF)
		if length == 0 {
			if value, length = ac.long(acc); length == 0 {
				return false
			}
		}
		acc <<= length
		n -= int(length)

		run, size := int(value>>4), uint(value&0x0F)
		if size == 0 {
			if run == 15 {
				zig += 15
				continue
			}
			if run != 0 {
				return false
			}
			break
		}

		zig += run
		if zig > 63 {
			return false
		}
		u := unzig[zig] & 63
		b[u] = extend(acc, size) * quant[zig]
		rows |= 1 << (u >> 3)
		flat = false
		acc <<= size
		n -= int(size)
	}
	r.acc, r.n, r.pos = acc, n, pos

	if flat {
		storeFlat(dst, c.stride, dc)
		b[0] = 0
		return true
	}
	idct(b, rows, dst, c.stride)
	*b = block{}
	return true
}

// firstAC decodes the first scan of a band of coefficients, for blocks that
// follow one another. It returns what is left of the end of band run.
func (r *bitReader) firstAC(h *huffman, blocks []coeffs, nonZero []uint64, start, end int, al uint, eobRun int) (int, bool) {
	data, acc, n, pos := r.data, r.acc, r.n, r.pos
	nonZero = nonZero[:len(blocks)]

	for i := 0; i < len(blocks); i++ {
		if eobRun > 0 {
			skip := min(eobRun, len(blocks)-i)
			eobRun -= skip
			i += skip - 1
			continue
		}

		b := &blocks[i]
		mask := nonZero[i]
		for zig := start; zig <= end; zig++ {
			if n < 32 {
				acc, n, pos = fill(data, acc, n, pos)
			}
			entry := h.lut[acc>>(64-lutBits)]
			value, length := uint8(entry>>8), uint(entry&0xFF)
			if length == 0 {
				if value, length = h.long(acc); length == 0 {
					return 0, false
				}
			}
			acc <<= length
			n -= int(length)

			run, size := int(value>>4), uint(value&0x0F)
			if size == 0 {
				if run == 15 {
					zig += 15
					continue
				}
				eobRun = 1<<run + int(acc>>1>>(63-uint(run))) - 1
				acc <<= uint(run)
				n -= run
				break
			}

			zig += run
			// a coefficient must fit in 16 bits, as any valid one does
			if zig > end || size+al > 15 {
				return 0, false
			}
			b[zig&63] = int16(extend(acc, size) << al)
			mask |= 1 << uint(zig)
			acc <<= size
			n -= int(size)
		}
		nonZero[i] = mask
	}

	r.acc, r.n, r.pos = acc, n, pos
	return eobRun, true
}

// refineAC decodes a scan that adds a bit to a band of coefficients, for
// blocks that follow one another. It returns what is left of the end of band
// run.
func (r *bitReader) refineAC(h *huffman, blocks []coeffs, nonZero []uint64, start, end int, al uint, eobRun int) (int, bool) {
	data, acc, n, pos := r.data, r.acc, r.n, r.pos
	nonZero = nonZero[:len(blocks)]
	delta := int16(1) << al
	band := ^uint64(0) << uint(start) & (^uint64(0) >> uint(63-end))

	for i := range blocks {
		b := &blocks[i]
		mask := nonZero[i]
		// refine holds the coefficients that were not zero before this scan,
		// and that are yet to be refined
		refine := mask & band
		zig := start

		for eobRun == 0 && zig <= end {
			if n < 32 {
				acc, n, pos = fill(data, acc, n, pos)
			}
			entry := h.lut[acc>>(64-lutBits)]
			value, length := uint8(entry>>8), uint(entry&0xFF)
			if length == 0 {
				if value, length = h.long(acc); length == 0 {
					return 0, false
				}
			}
			acc <<= length
			n -= int(length)

			run, size := int(value>>4), value&0x0F
			var added int16
			switch {
			case size == 1:
				added = delta
				if acc>>63 == 0 {
					added = -delta
				}
				acc <<= 1
				n--
			case size != 0:
				return 0, false
			case run != 15:
				eobRun = 1<<run + int(acc>>1>>(63-uint(run)))
				acc <<= uint(run)
				n -= run
			}
			if eobRun > 0 {
				break
			}

			// skip run zeros, refining what isn't zero up to the zero after
			// them
			for {
				// this is 64 if there is nothing left to refine, when run can
				// only go beyond that if the data is damaged
				next := bits.TrailingZeros64(refine)
				if zig+run < next || refine == 0 {
					zig += run
					break
				}
				run -= next - zig
				zig = next + 1

				if n < 1 {
					acc, n, pos = fill(data, acc, n, pos)
				}
				if acc>>63 != 0 {
					// the sign is all ones or all zeros
					sign := b[next&63] >> 15
					b[next&63] += (delta ^ sign) - sign
				}
				acc <<= 1
				n--
				refine &= refine - 1
			}
			if zig > end {
				return 0, false
			}
			if added != 0 {
				b[zig&63] = added
				mask |= 1 << uint(zig)
			}
			zig++
		}
		nonZero[i] = mask

		if eobRun > 0 {
			eobRun--
			for ; refine != 0; refine &= refine - 1 {
				if n < 1 {
					acc, n, pos = fill(data, acc, n, pos)
				}
				if acc>>63 != 0 {
					next := bits.TrailingZeros64(refine) & 63
					sign := b[next] >> 15
					b[next] += (delta ^ sign) - sign
				}
				acc <<= 1
				n--
			}
		}
	}

	r.acc, r.n, r.pos = acc, n, pos
	return eobRun, true
}
