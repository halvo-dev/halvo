// Package hook holds named pause points for deterministic race tests
// (SPEC-0003 AC-36, AC-38): a service calls Run at a point of its credential
// or revocation flow, and a test installs a function that blocks there
// until the interleaving it wants has happened. Production code installs
// nothing; Run is then one atomic load.
package hook

import (
	"context"
	"sync/atomic"
)

// Points of the credential and revocation flows.
const (
	// SessionAuthenticated: RequireSession authenticated the request, before
	// the handler reads any version (D43).
	SessionAuthenticated = "session.authenticated"
	// LoginVerified: the login password check passed, before the session
	// transaction.
	LoginVerified = "login.verified"
	// SftpVerified: the SFTP password check passed, before the grant
	// transaction.
	SftpVerified = "sftp.verified"
	// TokenChecked: a files or console token passed its first
	// authorization read, before the signing transaction.
	TokenChecked = "token.checked"
	// TokenLocked: inside the signing transaction, after the user and
	// server rows are locked and the versions read, before signing.
	TokenLocked = "token.locked"
	// PasswordVerified: the current password was verified and the new one
	// hashed, before the password-change transaction.
	PasswordVerified = "password.verified"
	// PasswordBumped: inside the password-change transaction, after the
	// version bump and the revocation, before commit.
	PasswordBumped = "password.bumped"
	// RevocationReserved: inside a revocation transaction, after the head
	// lock was taken and the seq reserved, before the entry is written.
	RevocationReserved = "revocation.reserved"
	// RevocationWritten: inside a revocation transaction, after the entry
	// and its commands are written, before commit.
	RevocationWritten = "revocation.written"
)

// Hooks is a set of pause points; the zero value runs nothing.
type Hooks struct {
	fn atomic.Pointer[func(ctx context.Context, point string)]
}

// Set installs fn (nil removes it). Only tests call it.
func (h *Hooks) Set(fn func(ctx context.Context, point string)) {
	if fn == nil {
		h.fn.Store(nil)
		return
	}
	h.fn.Store(&fn)
}

// Run calls the installed function, if any, at point.
func (h *Hooks) Run(ctx context.Context, point string) {
	if h == nil {
		return
	}
	if fn := h.fn.Load(); fn != nil {
		(*fn)(ctx, point)
	}
}
