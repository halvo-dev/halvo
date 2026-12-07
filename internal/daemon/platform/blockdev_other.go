//go:build !linux

package platform

// blockDevice is unknown off Linux (development only): IO weights are
// unsupported there.
func blockDevice(string) (major, minor uint32, ok bool) { return 0, 0, false }
