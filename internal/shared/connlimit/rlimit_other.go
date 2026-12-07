//go:build !unix

package connlimit

// RaiseNoFile has no RLIMIT_NOFILE outside Unix; the common default of
// 1024 stands in for it (SPEC-0014 D3).
func RaiseNoFile() (uint64, error) { return 1024, nil }
