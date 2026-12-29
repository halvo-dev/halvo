package auth

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/profile"
	"github.com/halvo/halvo/internal/shared/units"
)

// The own account: profile and preferences (SPEC-0009 D9, D25, D77, D81,
// D96; P-AUTH-09; TASK-0085). The preferences row is auth's
// (auth.account_preferences, 00075); a missing row or a NULL column is the
// default below. Timezone, language, preferences and security_notices need
// an authenticated session; a username change needs sudo (D9) and is
// limited to UsernameChangesPerWindow per UsernameChangeWindow, counted
// exactly under the user row lock.

// Profile limits and defaults (SPEC-0009 § Limits, D25).
const (
	UsernameChangesPerWindow = 3
	UsernameChangeWindow     = 30 * 24 * time.Hour

	DefaultTimezone           = "UTC"
	DefaultLanguage           = "en"
	DefaultConsoleFontSize    = 14
	DefaultConsoleScrollback  = 5000
	DefaultGraphPeriodMinutes = 5
	DefaultServersPerPage     = 25

	changeUsername     = "username"
	changeEmailRequest = "email_request"
)

// errUsernameTaken refuses a username another account has (409).
var errUsernameTaken = problem.New(apierrors.Conflict, "The username is already taken.")

// AccountDefaults are the instance defaults of the display preferences
// (settings app.default_navigation, app.default_console_font and
// app.units).
type AccountDefaults struct {
	Navigation  string
	ConsoleFont string
	// Units is the instance's app.units (SPEC-0014 D40); "" or an invalid
	// value is binary.
	Units string
}

// AccountDefaultsSource reads the instance defaults (wired from the
// settings store in app.go); nil is the product default (sidebar, system,
// binary).
type AccountDefaultsSource func(ctx context.Context) (AccountDefaults, error)

// SetAccountDefaults wires the instance preference defaults (set once at
// startup; nil restores the product defaults).
func (s *Service) SetAccountDefaults(fn AccountDefaultsSource) {
	if fn == nil {
		s.accountDefaults.Store(nil)
		return
	}
	s.accountDefaults.Store(&fn)
}

func (s *Service) defaults(ctx context.Context) (AccountDefaults, error) {
	d := AccountDefaults{Navigation: "sidebar", ConsoleFont: "system", Units: string(units.Binary)}
	if fn := s.accountDefaults.Load(); fn != nil {
		got, err := (*fn)(ctx)
		if err != nil {
			return AccountDefaults{}, fmt.Errorf("auth: account defaults: %w", err)
		}
		if got.Navigation != "" {
			d.Navigation = got.Navigation
		}
		if got.ConsoleFont != "" {
			d.ConsoleFont = got.ConsoleFont
		}
		if u, ok := units.Parse(got.Units); ok {
			d.Units = string(u)
		}
	}
	return d, nil
}

// Preferences are the typed display preferences (D25). Units "" follows
// the instance's app.units, which InstanceUnits carries (SPEC-0014 D40:
// the SPA of an account without admin.settings.read reads it here).
type Preferences struct {
	Navigation           string
	ConsoleFontFamily    string
	ConsoleFontSize      int
	ConsoleScrollback    int
	GraphPeriodMinutes   int
	Units                string
	InstanceUnits        string
	ContentWidth         string
	DashboardLayout      string
	ButtonStyle          string
	RedirectToAdmin      bool
	ServersPerPage       int
	HasCustomConsoleFont bool
	UseCustomConsoleFont bool
}

// Account is the own account as GET /api/client/account shows it.
type Account struct {
	ID                  string
	Username            string
	Email               string
	EmailVerified       bool
	FirstName           string
	LastName            string
	IsManagedExternally bool
	RootAdmin           bool
	HasPassword         bool
	Timezone            string
	Language            string
	Preferences         Preferences
	SecurityNotices     bool
	// SftpPasswordLogin is the D23 key-only switch (false: key-only SFTP;
	// auth.account_preferences, TASK-0151).
	SftpPasswordLogin bool
	CreatedAt         time.Time
	LastVisitAt       *time.Time
	DashboardSeenAt   *time.Time
}

// Account returns the user's account with the defaults applied.
func (s *Service) Account(ctx context.Context, userID string) (Account, error) {
	row, err := store.New(s.pool).GetAccount(ctx, userID)
	if db.IsNoRows(err) {
		return Account{}, ErrUnauthorized
	}
	if err != nil {
		return Account{}, fmt.Errorf("auth: account: %w", err)
	}
	d, err := s.defaults(ctx)
	if err != nil {
		return Account{}, err
	}
	return Account{
		ID: row.ID, Username: row.Username, Email: row.Email, EmailVerified: row.EmailVerified, RootAdmin: row.RootAdmin,
		FirstName: row.FirstName, LastName: row.LastName, IsManagedExternally: row.IsManagedExternally,
		HasPassword: row.HasPassword, Timezone: or(row.Timezone, DefaultTimezone), Language: or(row.Language, DefaultLanguage),
		Preferences: Preferences{
			Navigation: or(row.Navigation, d.Navigation), ConsoleFontFamily: or(row.ConsoleFontFamily, d.ConsoleFont),
			ConsoleFontSize: orInt(row.ConsoleFontSize, DefaultConsoleFontSize), ConsoleScrollback: orInt(row.ConsoleScrollback, DefaultConsoleScrollback),
			GraphPeriodMinutes: orInt(row.GraphPeriodMinutes, DefaultGraphPeriodMinutes), Units: deref(row.Units),
			InstanceUnits: d.Units,
			ContentWidth:  or(row.ContentWidth, "default"), DashboardLayout: or(row.DashboardLayout, "table"),
			ButtonStyle: deref(row.ButtonStyle), RedirectToAdmin: row.RedirectToAdmin,
			ServersPerPage:       orInt(row.ServersPerPage, DefaultServersPerPage),
			HasCustomConsoleFont: row.HasCustomConsoleFont, UseCustomConsoleFont: row.UseCustomConsoleFont,
		},
		SecurityNotices: row.SecurityNotices, SftpPasswordLogin: row.SftpPasswordLogin, CreatedAt: row.CreatedAt,
		LastVisitAt: row.LastVisitAt, DashboardSeenAt: row.DashboardSeenAt,
	}, nil
}

// SecurityNotices reports the user's per-user security-notice toggle
// (factor added or removed, email change; D77, D96): the mail module reads
// it here (TASK-0086). An unknown user or a missing row is the default,
// true. q may be a transaction or nil (the pool).
func (s *Service) SecurityNotices(ctx context.Context, q db.DBTX, userID string) (bool, error) {
	p, err := s.mailPreferences(ctx, q, userID)
	return p.SecurityNotices, err
}

// Language is the language the user's mails are rendered in (D25, D81);
// "en" without a stored choice.
func (s *Service) Language(ctx context.Context, q db.DBTX, userID string) (string, error) {
	p, err := s.mailPreferences(ctx, q, userID)
	return or(p.Language, DefaultLanguage), err
}

// StoredLanguage is the language the user chose (D25, D81); ok is false
// without a stored choice (or for an unknown user), so the mail module
// can fall back to app.default_locale (SPEC-0013 D16). q may be a
// transaction or nil (the pool).
func (s *Service) StoredLanguage(ctx context.Context, q db.DBTX, userID string) (string, bool, error) {
	p, err := s.mailPreferences(ctx, q, userID)
	if err != nil || p.Language == nil || *p.Language == "" {
		return "", false, err
	}
	return *p.Language, true, nil
}

func (s *Service) mailPreferences(ctx context.Context, q db.DBTX, userID string) (store.GetMailPreferencesRow, error) {
	if q == nil {
		q = s.pool
	}
	row, err := store.New(q).GetMailPreferences(ctx, userID)
	if db.IsNoRows(err) {
		return store.GetMailPreferencesRow{SecurityNotices: true}, nil
	}
	if err != nil {
		return store.GetMailPreferencesRow{SecurityNotices: true}, fmt.Errorf("auth: mail preferences: %w", err)
	}
	return row, nil
}

// AccountUpdate is a PATCH /api/client/account body after parsing; nil
// fields stay unchanged. Units: UnitsSet with Units "" sets "follow the
// instance" (null).
type AccountUpdate struct {
	Username             *string
	FirstName            *string // empty clears it, like LastName
	LastName             *string
	Timezone             *string
	Language             *string
	Navigation           *string
	ConsoleFontFamily    *string
	ConsoleFontSize      *int
	ConsoleScrollback    *int
	GraphPeriodMinutes   *int
	UnitsSet             bool
	Units                string
	SecurityNotices      *bool
	ContentWidth         *string
	DashboardLayout      *string
	ButtonStyle          *string
	RedirectToAdmin      *bool
	ServersPerPage       *int
	UseCustomConsoleFont *bool
}

// UpdateAccount applies in to the session user's account (PATCH
// /api/client/account): one transaction with the user row FOR UPDATE, the
// session re-validated (and its sudo ticket when the body names a
// username, D9), the username change limit, the names, the merged
// preferences row, account:username.change and account:profile.update (the
// changed keys) in the same transaction. Unchanged values record nothing.
// The username and the names of an externally managed account belong to the
// other system: a request with one of them is refused as a whole.
func (s *Service) UpdateAccount(ctx context.Context, sess Session, in AccountUpdate, c Client) (Account, error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return Account{}, ErrUnauthorized
	}
	names := AdminIdentityUpdate{FirstName: in.FirstName, LastName: in.LastName}
	fields := names.Validate()
	if in.Timezone != nil && !ValidTimezone(*in.Timezone) {
		fields = append(fields, problem.Field("/timezone", apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return Account{}, problem.Validation(fields...)
	}
	userID := sess.User.ID
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		u, err := q.LockAccountForUpdate(ctx, userID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if in.Username != nil && !u.IsManagedExternally {
			if err := s.requireSudo(ctx, tx, sess, u.AuthVersion, now); err != nil {
				return err
			}
		} else if err := s.requireSession(ctx, tx, sess, u.AuthVersion, now); err != nil {
			return err
		}
		if u.IsManagedExternally && (in.Username != nil || names.Present()) {
			return errManagedAccount
		}
		if fields := names.ValidateNames(u.FirstName, u.LastName); len(fields) > 0 {
			return problem.Validation(fields...)
		}
		if in.Username != nil && *in.Username != u.Username {
			if err := s.changeUsername(ctx, tx, u, *in.Username, c, now); err != nil {
				return err
			}
		}
		changed := names.changedNames(u.FirstName, u.LastName)
		if len(changed) > 0 {
			if err := q.SetUserIdentity(ctx, names.params(userID)); err != nil {
				return err
			}
		}
		preferences, err := s.mergePreferences(ctx, tx, userID, in, now)
		if err != nil {
			return err
		}
		changed = append(changed, preferences...)
		if len(changed) == 0 {
			return nil
		}
		return s.recordUser(ctx, tx, activity.AccountProfileUpdate, userID, u.RootAdmin, c, activity.AccountProfileUpdateProperties{Changed: changed})
	})
	if err != nil {
		var pe *problem.Error
		if errors.As(err, &pe) {
			return Account{}, err
		}
		return Account{}, fmt.Errorf("auth: update account: %w", err)
	}
	return s.Account(ctx, userID)
}

// AccountConsoleFont reads the signed-in user's uploaded font from the same
// row that carries the account's display preferences.
func (s *Service) AccountConsoleFont(ctx context.Context, sess Session) (data []byte, mime string, err error) {
	if sess.ID == 0 || sess.User.ID == "" {
		return nil, "", ErrUnauthorized
	}
	row, err := store.New(s.pool).GetAccountConsoleFont(ctx, sess.User.ID)
	if db.IsNoRows(err) {
		return nil, "", problem.New(apierrors.NotFound, "No custom console font is uploaded.")
	}
	if err != nil {
		return nil, "", fmt.Errorf("auth: read console font: %w", err)
	}
	return row.ConsoleFont, row.Mime, nil
}

// UploadAccountConsoleFont validates and replaces the account's font.
// The existing selection survives replacement.
func (s *Service) UploadAccountConsoleFont(ctx context.Context, sess Session, data []byte) error {
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	mime := profile.ConsoleFontMIME(ctx, data)
	if mime == "" {
		return problem.Validation(problem.Field("", apierrors.ValidationFailed))
	}
	return s.changeAccountConsoleFont(ctx, sess, func(q *store.Queries, now time.Time) error {
		return q.PutAccountConsoleFont(ctx, store.PutAccountConsoleFontParams{
			UserID: sess.User.ID, ConsoleFont: data, ConsoleFontMime: &mime, UpdatedAt: now,
		})
	})
}

// DeleteAccountConsoleFont clears the font and its selection atomically.
func (s *Service) DeleteAccountConsoleFont(ctx context.Context, sess Session) error {
	return s.changeAccountConsoleFont(ctx, sess, func(q *store.Queries, now time.Time) error {
		return q.DeleteAccountConsoleFont(ctx, store.DeleteAccountConsoleFontParams{UserID: sess.User.ID, UpdatedAt: now})
	})
}

func (s *Service) changeAccountConsoleFont(ctx context.Context, sess Session, change func(*store.Queries, time.Time) error) error {
	return s.ChangeOwnAccount(ctx, sess, Client{}, func(tx pgx.Tx, now time.Time) (activity.Name, error) {
		if err := change(store.New(tx), now); err != nil {
			return "", fmt.Errorf("auth: change console font: %w", err)
		}
		return "", nil
	})
}

// ChangeOwnAccount runs change in one transaction that holds the row of the
// session's user, like UpdateAccount, after it validated the session again
// (else ErrUnauthorized), and records the event change names, if any, as the
// user's own. A module that keeps a part of the account outside the auth
// schema changes it with this (the avatar, TASK-0548).
func (s *Service) ChangeOwnAccount(ctx context.Context, sess Session, c Client, change func(tx pgx.Tx, now time.Time) (activity.Name, error)) error {
	if sess.ID == 0 || sess.User.ID == "" {
		return ErrUnauthorized
	}
	return db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		version, err := store.New(tx).LockUserForUpdate(ctx, sess.User.ID)
		if db.IsNoRows(err) {
			return ErrUnauthorized
		}
		if err != nil {
			return fmt.Errorf("auth: lock the own account: %w", err)
		}
		now := s.clock.Now()
		if err := s.requireSession(ctx, tx, sess, version, now); err != nil {
			return err
		}
		event, err := change(tx, now)
		if err != nil || event == "" {
			return err
		}
		return s.recordUser(ctx, tx, event, sess.User.ID, sess.User.RootAdmin, c, nil)
	})
}

// requireSession re-validates the acting session inside a transaction that
// holds the user row: it still exists and is authenticated with the
// user's auth_version (else ErrUnauthorized).
func (s *Service) requireSession(ctx context.Context, tx pgx.Tx, sess Session, av int64, now time.Time) error {
	sv, err := store.New(tx).ValidSessionVersion(ctx, store.ValidSessionVersionParams{ID: sess.ID, UserID: sess.User.ID, Now: now})
	if db.IsNoRows(err) || (err == nil && sv != av) {
		return ErrUnauthorized
	}
	return err
}

// changeUsername sets a new username under the user row lock: at most
// UsernameChangesPerWindow per UsernameChangeWindow (429
// username_change_limited), unique (409 conflict).
func (s *Service) changeUsername(ctx context.Context, tx pgx.Tx, u store.LockAccountForUpdateRow, name string, c Client, now time.Time) error {
	if ValidateUsername(name) != nil {
		return problem.Validation(problem.Field("/username", apierrors.ValidationFailed))
	}
	if err := s.spendChange(ctx, tx, u.ID, changeUsername, UsernameChangesPerWindow, UsernameChangeWindow, apierrors.UsernameChangeLimited, now,
		"The username was changed too often. Please try again later."); err != nil {
		return err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	_, err = store.New(sp).SetUsername(ctx, store.SetUsernameParams{Username: name, ID: u.ID})
	if db.IsUniqueViolation(err) {
		_ = sp.Rollback(ctx)
		return errUsernameTaken
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return err
	}
	return s.recordUser(ctx, tx, activity.AccountUsernameChange, u.ID, u.RootAdmin, c,
		activity.AccountUsernameChangeProperties{OldName: u.Username, NewName: name})
}

// spendChange refuses when the user made limit changes of kind within
// window (the caller holds the user row FOR UPDATE, so the count is exact)
// and otherwise records one.
func (s *Service) spendChange(ctx context.Context, tx pgx.Tx, userID, kind string, limit int, window time.Duration, code apierrors.Code, now time.Time, detail string) error {
	q := store.New(tx)
	since := now.Add(-window)
	n, err := q.CountAccountChanges(ctx, store.CountAccountChangesParams{UserID: userID, Kind: kind, Since: since})
	if err != nil {
		return fmt.Errorf("auth: account changes: %w", err)
	}
	if int(n.N) >= limit {
		return &problem.Error{Code: code, Detail: detail, RetryAfter: max(n.Oldest.Add(window).Sub(now), time.Second)}
	}
	return q.InsertAccountChange(ctx, store.InsertAccountChangeParams{UserID: userID, Kind: kind, CreatedAt: now})
}

// mergePreferences merges in into the stored preferences row and returns
// the changed keys (account:profile.update's changed; preferences as
// "preferences.<name>").
func (s *Service) mergePreferences(ctx context.Context, tx pgx.Tx, userID string, in AccountUpdate, now time.Time) ([]string, error) {
	q := store.New(tx)
	cur, err := q.LockAccountPreferences(ctx, userID)
	if db.IsNoRows(err) {
		cur = store.LockAccountPreferencesRow{SecurityNotices: true}
	} else if err != nil {
		return nil, fmt.Errorf("auth: preferences: %w", err)
	}
	next := cur
	var changed []string
	// A value the body names is stored explicitly (also one equal to the
	// current default, so a later change of an instance default does not
	// move it); a key counts as changed when its stored value changes.
	setStr := func(key string, dst **string, v *string) {
		if v == nil || (*dst != nil && **dst == *v) {
			return
		}
		*dst = v
		changed = append(changed, key)
	}
	setInt := func(key string, dst **int32, v *int) {
		if v == nil || (*dst != nil && int(**dst) == *v) {
			return
		}
		n := int32(*v) //nolint:gosec // bounded by the parser (≤ 100 000)
		*dst = &n
		changed = append(changed, key)
	}
	setStr("timezone", &next.Timezone, in.Timezone)
	setStr("language", &next.Language, in.Language)
	setStr("preferences.navigation", &next.Navigation, in.Navigation)
	setStr("preferences.console_font_family", &next.ConsoleFontFamily, in.ConsoleFontFamily)
	setInt("preferences.console_font_size", &next.ConsoleFontSize, in.ConsoleFontSize)
	setInt("preferences.console_scrollback", &next.ConsoleScrollback, in.ConsoleScrollback)
	setInt("preferences.graph_period_minutes", &next.GraphPeriodMinutes, in.GraphPeriodMinutes)
	setStr("preferences.content_width", &next.ContentWidth, in.ContentWidth)
	setStr("preferences.dashboard_layout", &next.DashboardLayout, in.DashboardLayout)
	setStr("preferences.button_style", &next.ButtonStyle, in.ButtonStyle)
	setInt("preferences.servers_per_page", &next.ServersPerPage, in.ServersPerPage)
	if in.RedirectToAdmin != nil && *in.RedirectToAdmin != cur.RedirectToAdmin {
		next.RedirectToAdmin = *in.RedirectToAdmin
		changed = append(changed, "preferences.redirect_to_admin")
	}
	if in.UseCustomConsoleFont != nil && *in.UseCustomConsoleFont != cur.UseCustomConsoleFont {
		if *in.UseCustomConsoleFont && !cur.HasCustomConsoleFont {
			return nil, problem.Validation(problem.Field("/preferences/use_custom_console_font", apierrors.ValidationFailed))
		}
		next.UseCustomConsoleFont = *in.UseCustomConsoleFont
		changed = append(changed, "preferences.use_custom_console_font")
	}
	if in.UnitsSet && deref(cur.Units) != in.Units {
		next.Units = optString(in.Units)
		changed = append(changed, "preferences.units")
	}
	if in.SecurityNotices != nil && *in.SecurityNotices != cur.SecurityNotices {
		next.SecurityNotices = *in.SecurityNotices
		changed = append(changed, "security_notices")
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if err := q.UpsertAccountPreferences(ctx, store.UpsertAccountPreferencesParams{
		UserID: userID, Timezone: next.Timezone, Language: next.Language, Navigation: next.Navigation,
		ConsoleFontFamily: next.ConsoleFontFamily, ConsoleFontSize: next.ConsoleFontSize, ConsoleScrollback: next.ConsoleScrollback,
		GraphPeriodMinutes: next.GraphPeriodMinutes, Units: next.Units, SecurityNotices: next.SecurityNotices, UpdatedAt: now,
		ContentWidth: next.ContentWidth, DashboardLayout: next.DashboardLayout, ButtonStyle: next.ButtonStyle,
		RedirectToAdmin: next.RedirectToAdmin, ServersPerPage: next.ServersPerPage,
	}); err != nil {
		return nil, fmt.Errorf("auth: store preferences: %w", err)
	}
	if next.UseCustomConsoleFont != cur.UseCustomConsoleFont {
		if err := q.SetAccountConsoleFontUse(ctx, store.SetAccountConsoleFontUseParams{
			UserID: userID, Enabled: next.UseCustomConsoleFont, UpdatedAt: now,
		}); err != nil {
			return nil, fmt.Errorf("auth: select console font: %w", err)
		}
	}
	return changed, nil
}

// ValidTimezone reports whether tz is an IANA zone name the contract
// accepts (1–64 characters of [A-Za-z0-9_+/-]) that time.LoadLocation
// knows; "Local" (the panel host's zone) is not a zone name.
func ValidTimezone(tz string) bool {
	if tz == "" || len(tz) > 64 || tz == "Local" || !timezonePattern.MatchString(tz) {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

var timezonePattern = regexp.MustCompile(`^[A-Za-z0-9_+/-]+$`)

func or(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}

func orInt(p *int32, def int) int {
	if p == nil {
		return def
	}
	return int(*p)
}
