//go:build !linux

package cgroup

import "context"

// Seal is not supported outside Linux.
func Seal(context.Context, int, string) error { return ErrUnsupported }

// Own is not supported outside Linux.
func Own(context.Context, int, string) error { return ErrUnsupported }

// Sealed is not supported outside Linux.
func Sealed(context.Context, int, string) (bool, error) { return false, ErrUnsupported }

// Lend is not supported outside Linux.
func Lend(context.Context, int, string, int, func() error) error { return ErrUnsupported }
