//go:build !linux

package main

import (
	"net/netip"
	"os"
	"syscall"
)

func setProject(*os.File, uint32) error { return syscall.ENOTSUP }

func ping(netip.Addr) string { return "ping unsupported: not linux" }
