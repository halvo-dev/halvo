//go:build linux || darwin

package fs

// fchown applies a root's Owner to a private, not yet published descriptor.
// There is no public Chown (SPEC-0002 § fs extensions); tests replace this
// seam only to force a failure.
var fchown = chownFD
