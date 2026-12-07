//go:build !linux

package docker

import "time"

// kernelOOM: only Linux has /dev/kmsg.
func kernelOOM(string, time.Time) oomVerdict { return oomUnknown }
