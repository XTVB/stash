#include <stdint.h>

void scale_rows(const uint8_t *src, int src_stride, int height, uint8_t *dst, int width,
	const int32_t *start, const int32_t *offset, const int32_t *coeffs, const int32_t *sum, int shift);

void scale_columns(const uint8_t *src, uint8_t *dst, int dst_stride, int width, int height, int32_t *acc,
	const int32_t *start, const int32_t *offset, const int32_t *coeffs, const int32_t *sum, int shift);

// box_shrink averages each k by k block, or what there is of it at the right
// and bottom edges. sums is scratch space for width values.
void box_shrink(const uint8_t *src, int src_stride, int width, int height, uint8_t *dst, int k, uint32_t *sums);
