//go:build !linux

package mounts

import (
	"errors"
	"path/filepath"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// system is the non-Linux stub: halvod mounts need Linux (openat2,
// open_tree, mount_setattr, move_mount); every mount is skipped.
type system struct{}

var errUnsupported = errors.New("mounts: Linux required")

func openSystem(cfg Config) (*system, error) {
	if len(cfg.Roots) > 0 {
		return nil, errUnsupported
	}
	return &system{}, nil
}

func (*system) stage(string, string, string, []string, bool) (string, error) {
	return "", errUnsupported
}

func (*system) release(string) error { return nil }

func (*system) servers() ([]string, error) { return nil, nil }

func (*system) verifyIn(_, _ string, binds []runtime.Mount) []string {
	var out []string
	for _, b := range binds {
		out = append(out, filepath.Base(b.Source))
	}
	return out
}

// SameMountNamespace is true off Linux (no mount namespaces).
func SameMountNamespace() (bool, error) { return true, nil }

// Shared needs Linux.
func Shared(string, int) error { return errUnsupported }

// Receives needs Linux.
func Receives(string, int) error { return errUnsupported }
