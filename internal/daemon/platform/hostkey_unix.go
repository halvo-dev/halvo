//go:build linux || darwin

package platform

import (
	"crypto/rand"
	"syscall"
)

const nofollow = syscall.O_NOFOLLOW

var randReader = rand.Reader
