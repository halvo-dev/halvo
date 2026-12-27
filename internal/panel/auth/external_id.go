package auth

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

var userExternalIDPattern = regexp.MustCompile(`^[.]*[A-Za-z0-9_:-][A-Za-z0-9._:-]*$`)

// ValidUserExternalID checks the exact, case-sensitive ID accepted by the user API.
func ValidUserExternalID(id string) bool {
	return len(id) <= 64 && userExternalIDPattern.MatchString(id)
}

func validUserName(name string) bool {
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 64 &&
		strings.IndexFunc(name, unicode.IsControl) == -1
}

// newUnsafeName reports a name that replaces another one and contains a
// character that controls the writing direction (U+202E and the like) or
// breaks the line (U+2028, U+2029): shown to other people, it could disguise
// the text around it. Other invisible characters stay allowed, because some
// scripts need joiners inside a name.
func newUnsafeName(name *string, stored string) bool {
	return name != nil && *name != stored &&
		strings.ContainsFunc(*name, func(r rune) bool { return unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp) })
}

var (
	ErrUserExternalIDTaken = &problem.Error{
		Code: apierrors.Conflict, Detail: "The external ID is used by another user.",
		Fields: []problem.FieldError{problem.Field("/external_id", apierrors.Conflict)},
	}
	errManagedAccount = problem.New(apierrors.Conflict, "This account is managed externally.")
)

func userExternalIDTaken(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "users_external_id"
}

// AdminIdentityUpdate contains the identity fields writable by administrators.
// ExternalIDSet with a nil ExternalID clears the ID. An update of the own
// account (AccountUpdate) sets its two names through it as well.
type AdminIdentityUpdate struct {
	ExternalIDSet       bool
	ExternalID          *string
	IsManagedExternally *bool
	FirstName           *string
	LastName            *string
}

func (in AdminIdentityUpdate) Present() bool {
	return in.ExternalIDSet || in.IsManagedExternally != nil || in.FirstName != nil || in.LastName != nil
}

// Validate checks the rules that every stored value meets. ValidateNames
// checks the rest.
func (in AdminIdentityUpdate) Validate() []problem.FieldError {
	var fields []problem.FieldError
	if in.ExternalIDSet && in.ExternalID != nil && !ValidUserExternalID(*in.ExternalID) {
		fields = append(fields, problem.Field("/external_id", apierrors.ValidationFailed))
	}
	if in.FirstName != nil && !validUserName(*in.FirstName) {
		fields = append(fields, problem.Field("/first_name", apierrors.ValidationFailed))
	}
	if in.LastName != nil && !validUserName(*in.LastName) {
		fields = append(fields, problem.Field("/last_name", apierrors.ValidationFailed))
	}
	return fields
}

// ValidateNames refuses direction characters and line separators in a name
// that differs from the stored one (firstName, lastName; empty for a new
// account). A name stored before this rule stays valid, so it does not block a
// change of other fields.
func (in AdminIdentityUpdate) ValidateNames(firstName, lastName string) []problem.FieldError {
	var fields []problem.FieldError
	if newUnsafeName(in.FirstName, firstName) {
		fields = append(fields, problem.Field("/first_name", apierrors.ValidationFailed))
	}
	if newUnsafeName(in.LastName, lastName) {
		fields = append(fields, problem.Field("/last_name", apierrors.ValidationFailed))
	}
	return fields
}

// changedNames returns the keys of the names that differ from the stored ones.
func (in AdminIdentityUpdate) changedNames(firstName, lastName string) []string {
	return activity.Changed(
		activity.Field("first_name", in.FirstName != nil && *in.FirstName != firstName),
		activity.Field("last_name", in.LastName != nil && *in.LastName != lastName),
	)
}

func (in AdminIdentityUpdate) params(userID string) store.SetUserIdentityParams {
	return store.SetUserIdentityParams{
		ID: userID, ExternalIDSet: in.ExternalIDSet, ExternalID: in.ExternalID,
		IsManagedExternally: in.IsManagedExternally, FirstName: in.FirstName, LastName: in.LastName,
	}
}

// SetIdentity changes a target's billing identity and names under the same
// permission and dominance checks as an admin username change.
func (a Admin) SetIdentity(ctx context.Context, actor AdminActor, targetID string, in AdminIdentityUpdate) error {
	if fields := in.Validate(); len(fields) != 0 {
		return problem.Validation(fields...)
	}
	rule := adminRule{op: permissions.AdminUsersManage, class: ClassCredentials}
	return a.run(ctx, actor, targetID, rule, false, func(c *adminTx) error {
		if fields := in.ValidateNames(c.target.FirstName, c.target.LastName); len(fields) != 0 {
			return problem.Validation(fields...)
		}
		managedChanged := in.IsManagedExternally != nil && *in.IsManagedExternally != c.target.IsManagedExternally
		changed := append(activity.Changed(
			activity.Field("external_id", in.ExternalIDSet && deref(in.ExternalID) != deref(c.target.ExternalID)),
			activity.Field("is_managed_externally", managedChanged),
		), in.changedNames(c.target.FirstName, c.target.LastName)...)
		if len(changed) == 0 {
			return nil
		}
		if err := c.q.SetUserIdentity(ctx, in.params(c.target.ID)); err != nil {
			if userExternalIDTaken(err) {
				return ErrUserExternalIDTaken
			}
			return err
		}
		if managedChanged && *in.IsManagedExternally {
			if _, err := c.q.DeleteUserTickets(ctx, store.DeleteUserTicketsParams{UserID: &c.target.ID, Purpose: PurposeEmailChange}); err != nil {
				return err
			}
		}
		props, err := (genactivity.AdminUserUpdateProperties{Changed: changed}).Build()
		if err != nil {
			return err
		}
		return a.s.record(ctx, c.tx, c.event(genactivity.AdminUserUpdate, props, actor.Client))
	})
}
