//go:build arm64 && cgo

package passages

/*
#include <arm_neon.h>
static void products(const int8_t *a, const int8_t *b, int32_t *out) {
 int32x4_t dot = vdupq_n_s32(0), aa = dot, bb = dot;
 for (int i = 0; i < 256; i += 8) {
   int8x8_t x = vld1_s8(a+i), y = vld1_s8(b+i);
   dot = vpadalq_s16(dot, vmull_s8(x,y));
   aa = vpadalq_s16(aa, vmull_s8(x,x));
   bb = vpadalq_s16(bb, vmull_s8(y,y));
 }
 out[0] = vaddvq_s32(dot); out[1] = vaddvq_s32(aa); out[2] = vaddvq_s32(bb);
}
*/
import "C"
import "unsafe"

func products(a, b *Codes) (int32, int32, int32) {
	var out [3]C.int32_t
	C.products((*C.int8_t)(unsafe.Pointer(a)), (*C.int8_t)(unsafe.Pointer(b)), &out[0])
	return int32(out[0]), int32(out[1]), int32(out[2])
}
