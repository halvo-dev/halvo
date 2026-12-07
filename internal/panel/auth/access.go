package auth

import (
	"time"

	"github.com/halvo/halvo/gen/permissions"
)

// The access matrix (SPEC-0009 D38, D49, D63, § Access matrix; S-01,
// T-A02). contracts/access.yaml is the normative table and gen/permissions
// its generated form; Admit applies one cell to a session.

// Credential returns the matrix column of a session state.
func Credential(state string) permissions.Credential {
	switch state {
	case StateAuthenticated:
		return permissions.CredentialAuthenticated
	case StateMfaPending:
		return permissions.CredentialMfaPending
	case StateMfaSetupRequired:
		return permissions.CredentialMfaSetupRequired
	default:
		return permissions.CredentialNoSession
	}
}

// Admit applies the cell of class and the session's state at now: nil when
// the cell allows the session; ErrMfaRequired when the state is refused (or
// the cell is unknown: everything not listed is refused);
// ErrSudoRequired when the cell needs a sudo ticket the session lacks;
// ErrRootSessionRequired when it needs a human root admin in sudo mode
// (D49). Further conditions of a row (first-factor enrollment only without
// a factor, the MFA challenge only for the user's factor kinds) are checked
// by the caller.
func Admit(class permissions.RouteClass, sess Session, now time.Time) error {
	access, ok := permissions.ClassAccess(class, Credential(sess.State))
	if !ok {
		return ErrMfaRequired
	}
	switch access {
	case permissions.AccessAllow:
		return nil
	case permissions.AccessSudo:
		if !sess.Sudo(now) {
			return ErrSudoRequired
		}
		return nil
	case permissions.AccessRootSudo:
		if !sess.User.RootAdmin {
			return ErrRootSessionRequired
		}
		if !sess.Sudo(now) {
			return ErrSudoRequired
		}
		return nil
	default:
		return ErrMfaRequired
	}
}

// KeyCredential returns the matrix column of an API key kind.
func KeyCredential(kind KeyKind) permissions.Credential {
	if kind == KeyApplication {
		return permissions.CredentialApplicationKey
	}
	return permissions.CredentialAccountKey
}

// AdmitKey applies the cell of class and the key kind (D38): nil when the
// matrix lets the kind through (the client class for account keys, the
// application class for application keys, the public routes), else
// ErrKeyNotAllowed (everything not listed is refused). A key never holds a
// sudo ticket, so a sudo or root_sudo cell refuses it too.
func AdmitKey(class permissions.RouteClass, kind KeyKind) error {
	if kind != KeyAccount && kind != KeyApplication {
		return ErrKeyNotAllowed
	}
	access, ok := permissions.ClassAccess(class, KeyCredential(kind))
	if !ok || access != permissions.AccessAllow {
		return ErrKeyNotAllowed
	}
	return nil
}
