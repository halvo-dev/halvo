//go:build !linux

package platform

func reclaimRoot(string, ...string) error { return errImageLinux }
