//go:build unix

package doctor

import "syscall"

const syscallNoFollow = syscall.O_NOFOLLOW
