#include "textflag.h"

// Linux arm64: prctl(22 /* SET_SECCOMP */, 2 /* FILTER */, program, 0, 0).
TEXT ·setSandboxFilter(SB), NOSPLIT, $0-16
	MOVD $167, R8
	MOVD $22, R0
	MOVD $2, R1
	MOVD program+0(FP), R2
	MOVD ZR, R3
	MOVD ZR, R4
	SVC $0
	CMP $0, R0
	BGE ok
	NEG R0, R0
	MOVD R0, ret+8(FP)
	RET
ok:
	MOVD ZR, ret+8(FP)
	RET

// Linux arm64: seccomp(1 /* SET_MODE_FILTER */, 1 /* TSYNC */, program).
TEXT ·setThreadsFilter(SB), NOSPLIT, $0-16
	MOVD $277, R8
	MOVD $1, R0
	MOVD $1, R1
	MOVD program+0(FP), R2
	SVC $0
	MOVD R0, ret+8(FP)
	RET
