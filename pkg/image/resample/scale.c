#include "scale.h"

#include <string.h>

// These are in C because the compiler vectorises the loops, which the Go
// compiler doesn't.

static inline uint8_t clamp(int32_t v) {
	return v < 0 ? 0 : v > 255 ? 255 : v;
}

// If shift isn't 0 then the coefficients add up to 1 << shift, and the average
// is rounded. Otherwise they add up to sum, and it is truncated.
static inline uint8_t average(int32_t acc, int32_t sum, int shift) {
	return clamp(shift ? (acc + (1 << (shift - 1))) >> shift : acc / sum);
}

void scale_rows(const uint8_t *src, int src_stride, int height, uint8_t *dst, int width,
	const int32_t *start, const int32_t *offset, const int32_t *coeffs, const int32_t *sum, int shift) {
	for (int y = 0; y < height; y++) {
		const uint8_t *row = src + (size_t)y * src_stride;
		uint8_t *out = dst + (size_t)y * width;
		for (int x = 0; x < width; x++) {
			const uint8_t *in = row + start[x];
			const int32_t *c = coeffs + offset[x];
			int n = offset[x + 1] - offset[x];
			int32_t acc = 0;
			for (int i = 0; i < n; i++) {
				acc += c[i] * in[i];
			}
			out[x] = average(acc, sum[x], shift);
		}
	}
}

void scale_columns(const uint8_t *src, uint8_t *dst, int dst_stride, int width, int height, int32_t *restrict acc,
	const int32_t *start, const int32_t *offset, const int32_t *coeffs, const int32_t *sum, int shift) {
	for (int y = 0; y < height; y++) {
		const uint8_t *row = src + (size_t)start[y] * width;
		uint8_t *out = dst + (size_t)y * dst_stride;
		memset(acc, 0, width * sizeof(*acc));
		for (int i = offset[y]; i < offset[y + 1]; i++, row += width) {
			int32_t c = coeffs[i];
			for (int x = 0; x < width; x++) {
				acc[x] += c * row[x];
			}
		}
		// the compiler makes a loop for each case of shift
		for (int x = 0; x < width; x++) {
			out[x] = average(acc[x], sum[y], shift);
		}
	}
}

// k is a constant in most of the calls below, for which the compiler makes a
// faster loop.
static inline __attribute__((always_inline)) void box_shrink_by(const uint8_t *src, int src_stride, int width, int height,
	uint8_t *dst, int k, uint32_t *restrict sums) {
	for (int y = 0; y < height; y += k) {
		int rows = height - y < k ? height - y : k;
		memset(sums, 0, width * sizeof(*sums));
		for (int i = 0; i < rows; i++, src += src_stride) {
			for (int x = 0; x < width; x++) {
				sums[x] += src[x];
			}
		}

		int x = 0;
		uint32_t n = rows * k;
		for (; x + k <= width; x += k) {
			uint32_t sum = n / 2;
			for (int i = 0; i < k; i++) {
				sum += sums[x + i];
			}
			*dst++ = sum / n;
		}
		if (x < width) {
			n = rows * (width - x);
			uint32_t sum = n / 2;
			for (; x < width; x++) {
				sum += sums[x];
			}
			*dst++ = sum / n;
		}
	}
}

void box_shrink(const uint8_t *src, int src_stride, int width, int height, uint8_t *dst, int k, uint32_t *sums) {
	switch (k) {
	case 2: box_shrink_by(src, src_stride, width, height, dst, 2, sums); break;
	case 3: box_shrink_by(src, src_stride, width, height, dst, 3, sums); break;
	case 4: box_shrink_by(src, src_stride, width, height, dst, 4, sums); break;
	default: box_shrink_by(src, src_stride, width, height, dst, k, sums);
	}
}
