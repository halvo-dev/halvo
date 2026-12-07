package tlsacme

// LockDir exposes lockDir to the tests.
var LockDir = lockDir

// SetPromoteHook replaces the promotion step hook until restore runs.
func SetPromoteHook(f func(step string) error) (restore func()) {
	old := promoteHook
	promoteHook = f
	return func() { promoteHook = old }
}
