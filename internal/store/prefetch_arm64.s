#include "textflag.h"

// func prefetchAll(at *unsafe.Pointer, n int)
TEXT ·prefetchAll(SB), NOSPLIT, $0-16
	MOVD at+0(FP), R0
	MOVD n+8(FP), R1
	CBZ  R1, done

next:
	MOVD.P 8(R0), R2
	PRFM   (R2), PLDL1KEEP
	ADD    $64, R2
	PRFM   (R2), PLDL1KEEP
	SUBS   $1, R1
	BNE    next

done:
	RET
