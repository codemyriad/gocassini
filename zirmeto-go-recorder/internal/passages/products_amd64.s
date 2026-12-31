#include "textflag.h"

// SSE2 is in the amd64 baseline. Sign extend eight bytes to words, then
// PMADDWD sums pairs of signed products into 32-bit lanes.
TEXT ·products(SB), NOSPLIT, $0-28
 MOVQ a+0(FP), AX
 MOVQ b+8(FP), BX
 MOVQ $32, CX
 PXOR X4,X4
 PXOR X5,X5
 PXOR X6,X6
loop:
 MOVQ (AX), X0
 MOVQ (BX), X1
 PUNPCKLBW X0,X0
 PUNPCKLBW X1,X1
 PSRAW $8,X0
 PSRAW $8,X1
 MOVOU X0,X2
 PMADDWL X1,X2
 PMADDWL X0,X0
 PMADDWL X1,X1
 PADDL X2,X4
 PADDL X0,X5
 PADDL X1,X6
 ADDQ $8, AX
 ADDQ $8, BX
 DECQ CX
 JNZ loop
#define SUM(x, dest) PSHUFL $0x4e,x,X0; PADDL X0,x; PSHUFL $0xb1,x,X0; PADDL X0,x; MOVL x,dest
 SUM(X4,dot+16(FP))
 SUM(X5,aa+20(FP))
 SUM(X6,bb+24(FP))
 RET
