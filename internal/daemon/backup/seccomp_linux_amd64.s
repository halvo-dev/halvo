#include "textflag.h"

// Linux amd64: prctl(22 /* SET_SECCOMP */, 2 /* FILTER */, program, 0, 0).
TEXT ·setSandboxFilter(SB), NOSPLIT, $0-16
	MOVQ $157, AX
	MOVQ $22, DI
	MOVQ $2, SI
	MOVQ program+0(FP), DX
	XORQ R10, R10
	XORQ R8, R8
	SYSCALL
	TESTQ AX, AX
	JGE ok
	NEGQ AX
	MOVQ AX, ret+8(FP)
	RET
ok:
	MOVQ $0, ret+8(FP)
	RET
