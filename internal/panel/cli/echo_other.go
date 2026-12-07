//go:build !unix

package cli

// noEcho cannot turn echo off on this platform; the password is still read
// only from stdin.
func noEcho(terminal) func() { return func() {} }
