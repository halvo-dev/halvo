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
// ExternalIDSet with a nil ExternalID clears the ID.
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
		managedChanged := in.IsManagedExternally != nil && *in.IsManagedExternally != c.target.IsManagedExternally
		changed := activity.Changed(
			activity.Field("external_id", in.ExternalIDSet && deref(in.ExternalID) != deref(c.target.ExternalID)),
			activity.Field("is_managed_externally", managedChanged),
			activity.Field("first_name", in.FirstName != nil && *in.FirstName != c.target.FirstName),
			activity.Field("last_name", in.LastName != nil && *in.LastName != c.target.LastName),
		)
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
