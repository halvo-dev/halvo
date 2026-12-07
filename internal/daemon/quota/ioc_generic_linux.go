//go:build linux && !(ppc64 || ppc64le || mips || mipsle || mips64 || mips64le)

package quota

// asm-generic ioctl encoding (amd64, arm64, riscv64, ...): 2 direction bits
// at bit 30, read = 2, write = 1.
const iocDirShift, iocRead, iocWrite = 30, 2, 1

// FS_IOC_FSGETXATTR = _IOR('X', 31, struct fsxattr) and
// FS_IOC_FSSETXATTR = _IOW('X', 32, struct fsxattr); x/sys v0.50.0 has no
// constants for them.
const (
	fsIocGetXattr uintptr = iocRead<<iocDirShift | 28<<16 | 'X'<<8 | 31
	fsIocSetXattr uintptr = iocWrite<<iocDirShift | 28<<16 | 'X'<<8 | 32
)
