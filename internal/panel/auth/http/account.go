package http

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/i18n"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/upload"
	"github.com/halvo/halvo/internal/panel/profile"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The own account (SPEC-0009 D9, D25, D26, D33, D46, D63, D80, D88, D92;
// TASK-0085): profile, email change and deletion. Every body is read
// strictly (S-07: unknown members, wrong types and out-of-range values are
// 422 with a pointer); tokens and passwords are secret.Secret from the
// parser on (S-13).

// Enumerations of AccountPreferences (the contract's closed lists). The
// languages are i18n.Locales.
var (
	navigations      = []string{"sidebar", "top", "mixed"}
	consoleFonts     = []string{"system", "jetbrains_mono", "fira_code", "source_code_pro", "ibm_plex_mono"}
	unitValues       = []string{"binary", "decimal"}
	contentWidths    = []string{"default", "narrow", "wide", "full"}
	dashboardLayouts = []string{"grid", "table"}
	buttonStyles     = []string{"icon", "icon_button"}
)

// ParseAccountUpdate reads an AccountUpdate strictly: at least one member;
// username (pattern of SPEC-0001), timezone (an IANA zone time.LoadLocation
// knows), language, preferences (each member optional, units null =
// follow the instance) and security_notices.
func ParseAccountUpdate(obj jsonbody.Object) (auth.AccountUpdate, error) {
	var f jsonbody.Fields
	var in auth.AccountUpdate
	f.Only("", obj, "username", "first_name", "last_name", "timezone", "language", "preferences", "security_notices")
	if len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed)
	}
	if v, ok := f.String("", obj, "username", false); ok {
		if auth.ValidateUsername(v) != nil {
			f.Add("/username", apierrors.ValidationFailed)
		}
		in.Username = &v
	}
	if v, ok := f.String("", obj, "first_name", false); ok {
		in.FirstName = &v
	}
	if v, ok := f.String("", obj, "last_name", false); ok {
		in.LastName = &v
	}
	for _, e := range (auth.AdminIdentityUpdate{FirstName: in.FirstName, LastName: in.LastName}).Validate() {
		f.Add(e.Pointer, e.Code)
	}
	if v, ok := f.String("", obj, "timezone", false); ok {
		if !auth.ValidTimezone(v) {
			f.Add("/timezone", apierrors.ValidationFailed)
		}
		in.Timezone = &v
	}
	in.Language = enumMember(&f, "", obj, "language", i18n.Locales)
	in.SecurityNotices = boolMember(&f, "", obj, "security_notices")
	if _, ok := obj["preferences"]; ok {
		if p, ok := f.Object("", obj, "preferences"); ok {
			const pre = "/preferences"
			f.Only(pre, p, "navigation", "console_font_family", "console_font_size", "console_scrollback", "graph_period_minutes", "units",
				"content_width", "dashboard_layout", "button_style", "redirect_to_admin", "servers_per_page", "use_custom_console_font")
			in.Navigation = enumMember(&f, pre, p, "navigation", navigations)
			in.ConsoleFontFamily = enumMember(&f, pre, p, "console_font_family", consoleFonts)
			in.ConsoleFontSize = intMember(&f, pre, p, "console_font_size", 10, 24)
			in.ConsoleScrollback = intMember(&f, pre, p, "console_scrollback", 500, 100000)
			in.GraphPeriodMinutes = intMember(&f, pre, p, "graph_period_minutes", 1, 60)
			in.ContentWidth = enumMember(&f, pre, p, "content_width", contentWidths)
			in.DashboardLayout = enumMember(&f, pre, p, "dashboard_layout", dashboardLayouts)
			in.ButtonStyle = enumMember(&f, pre, p, "button_style", buttonStyles)
			in.RedirectToAdmin = boolMember(&f, pre, p, "redirect_to_admin")
			in.ServersPerPage = intMember(&f, pre, p, "servers_per_page", 1, 100)
			in.UseCustomConsoleFont = boolMember(&f, pre, p, "use_custom_console_font")
			if v, ok := p["units"]; ok {
				in.UnitsSet = true
				if v != nil {
					s, isString := v.(string)
					if !isString || !slices.Contains(unitValues, s) {
						f.Add(pre+"/units", apierrors.ValidationFailed)
					}
					in.Units = s
				}
			}
		}
	}
	if err := f.Err(); err != nil {
		return auth.AccountUpdate{}, err
	}
	return in, nil
}

func boolMember(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *bool {
	raw, present := obj[name]
	if !present {
		return nil
	}
	value, ok := raw.(bool)
	if !ok {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
		return nil
	}
	return &value
}

func enumMember(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, allowed []string) *string {
	v, ok := f.String(prefix, obj, name, false)
	if !ok {
		return nil
	}
	if !slices.Contains(allowed, v) {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
	}
	return &v
}

func intMember(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, lo, hi int64) *int {
	if _, ok := obj[name]; !ok {
		return nil
	}
	n, ok := f.Int(prefix, obj, name, lo, hi)
	if !ok {
		return nil
	}
	v := int(n)
	return &v
}

// accountOut is the Account schema of a, with the picture as its user sees it.
func (h *Handlers) accountOut(ctx context.Context, a auth.Account) (openapi.Account, error) {
	out := accountJSON(a)
	if h.avatars == nil {
		return out, nil
	}
	addresses, err := h.avatars.Addresses(ctx, authz.Subject{UserID: a.ID}, "", []string{a.ID})
	if err != nil {
		return out, err
	}
	uploaded, err := h.avatars.Uploaded(ctx, a.ID)
	if err != nil {
		return out, err
	}
	enabled, err := h.avatars.UploadEnabled(ctx)
	if err != nil {
		return out, err
	}
	if address, ok := addresses[a.ID]; ok {
		out.AvatarUrl = &address
	}
	has := uploaded[a.ID]
	out.HasUploadedAvatar, out.AvatarUploadEnabled = &has, &enabled
	return out, nil
}

func accountJSON(a auth.Account) openapi.Account {
	width := openapi.AccountPreferencesContentWidth(a.Preferences.ContentWidth)
	layout := openapi.AccountPreferencesDashboardLayout(a.Preferences.DashboardLayout)
	p := openapi.AccountPreferences{
		Navigation: openapi.AccountPreferencesNavigation(a.Preferences.Navigation), ConsoleFontFamily: openapi.AccountPreferencesConsoleFontFamily(a.Preferences.ConsoleFontFamily),
		ConsoleFontSize: a.Preferences.ConsoleFontSize, ConsoleScrollback: a.Preferences.ConsoleScrollback, GraphPeriodMinutes: a.Preferences.GraphPeriodMinutes,
		ContentWidth: &width, DashboardLayout: &layout, RedirectToAdmin: &a.Preferences.RedirectToAdmin,
		ServersPerPage: &a.Preferences.ServersPerPage, HasCustomConsoleFont: &a.Preferences.HasCustomConsoleFont,
		UseCustomConsoleFont: &a.Preferences.UseCustomConsoleFont,
	}
	if a.Preferences.ButtonStyle != "" {
		style := openapi.AccountPreferencesButtonStyle(a.Preferences.ButtonStyle)
		p.ButtonStyle = &style
	}
	if a.Preferences.Units != "" {
		u := openapi.AccountPreferencesUnits(a.Preferences.Units)
		p.Units = &u
	}
	// SPEC-0014 D40: the instance's app.units for an account that follows it
	// (readable without admin.settings.read).
	if a.Preferences.InstanceUnits != "" {
		u := openapi.AccountPreferencesInstanceUnits(a.Preferences.InstanceUnits)
		p.InstanceUnits = &u
	}
	return openapi.Account{
		Id: a.ID, Username: a.Username, Email: a.Email, EmailVerified: a.EmailVerified, RootAdmin: a.RootAdmin, HasPassword: a.HasPassword,
		FirstName: &a.FirstName, LastName: &a.LastName, IsManagedExternally: &a.IsManagedExternally,
		Timezone: a.Timezone, Language: openapi.AccountLanguage(a.Language), Preferences: p, SecurityNotices: a.SecurityNotices,
		Sftp: openapi.SftpSettings{PasswordLogin: a.SftpPasswordLogin}, CreatedAt: a.CreatedAt.UTC(),
		LastVisitAt: a.LastVisitAt, DashboardSeenAt: a.DashboardSeenAt,
	}
}

func (h *Handlers) writeAccount(w http.ResponseWriter, r *http.Request, a auth.Account) {
	out, err := h.accountOut(r.Context(), a)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonbody.Write(w, http.StatusOK, out)
}

// GetAccount implements GET /api/client/account (D25).
func (h *Handlers) GetAccount(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	a, err := h.svc.Account(r.Context(), sess.User.ID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeAccount(w, r, a)
}

// UpdateAccount implements PATCH /api/client/account (D9, D25): an
// authenticated session; a username additionally needs sudo.
func (h *Handlers) UpdateAccount(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseAccountUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	a, err := h.svc.UpdateAccount(r.Context(), sess, in, client(r))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	h.writeAccount(w, r, a)
}

// GetAccountConsoleFont serves the request's own font with its detected type.
func (h *Handlers) GetAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	data, mime, err := h.svc.AccountConsoleFont(r.Context(), sess)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// WithUploads wires the reader of the font upload, which the panel shares with
// its pictures.
func (h *Handlers) WithUploads(u *upload.Reader) *Handlers {
	h.uploads = u
	return h
}

// UploadAccountConsoleFont accepts a bounded raw font for the session owner.
// A body over 16 KiB takes a place (package upload) and has it until the font
// is stored.
func (h *Handlers) UploadAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	tooLarge := problem.Validation(problem.Field("", apierrors.ValidationFailed))
	if r.ContentLength > profile.ConsoleFontLimit {
		problem.Write(w, r, h.logger, tooLarge)
		return
	}
	data, done, err := h.uploads.Read(r, sess.User.ID, profile.ConsoleFontLimit, tooLarge)
	defer done()
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := h.svc.UploadAccountConsoleFont(r.Context(), sess, data); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteAccountConsoleFont clears the session owner's uploaded font.
func (h *Handlers) DeleteAccountConsoleFont(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	if err := h.svc.DeleteAccountConsoleFont(r.Context(), sess); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ParseEmailChange reads an EmailChangeRequest strictly: exactly email, a
// string of 3–254 characters without U+0000 (the address rules are the
// service's).
func ParseEmailChange(obj jsonbody.Object) (string, error) {
	var f jsonbody.Fields
	f.Only("", obj, "email")
	email, ok := f.String("", obj, "email", true)
	if ok && (utf8.RuneCountInString(email) < 3 || utf8.RuneCountInString(email) > maxEmailBytes || strings.ContainsRune(email, 0)) {
		f.Add("/email", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return "", err
	}
	return email, nil
}

// RequestEmailChange implements POST /api/client/account/email (D9, D33,
// D46; sudo by the access matrix): 202 with an empty body.
func (h *Handlers) RequestEmailChange(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	email, err := ParseEmailChange(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := h.svc.RequestEmailChange(r.Context(), sess, email, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}

// ParseEmailChangeConfirm reads an EmailChangeConfirm strictly: exactly
// token, 1–128 characters of base64url (the fragment token of the link,
// D80).
func ParseEmailChangeConfirm(obj jsonbody.Object) (secret.Secret, error) {
	var f jsonbody.Fields
	f.Only("", obj, "token")
	tok, ok := f.String("", obj, "token", true)
	if ok && (len(tok) < 1 || len(tok) > maxTokenBytes || !base64URLPattern.MatchString(tok)) {
		f.Add("/token", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		return secret.Secret{}, err
	}
	return secret.New(tok), nil
}

// ConfirmEmailChange implements POST /api/client/account/email/confirm
// (D46, D63, D80): the mail link, with or without a session; it never
// creates or changes a session (the change deletes every session of the
// user). A token in the query (?token=) is refused: the link carries it
// only in the fragment.
func (h *Handlers) ConfirmEmailChange(w http.ResponseWriter, r *http.Request) {
	if h.refuseKey(w, r) {
		return
	}
	if r.URL.Query().Has("token") {
		problem.Write(w, r, h.logger, problem.New(apierrors.BadRequest, "The token belongs in the request body."))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	tok, err := ParseEmailChangeConfirm(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	if err := h.svc.ConfirmEmailChange(r.Context(), tok, client(r)); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// ParseAccountDelete reads an AccountDelete strictly: nothing (D88, D92),
// password (1–1024 characters, at most 1024 bytes) or a passkey assertion
// of a sudo challenge (challenge_id and credential), never both.
func ParseAccountDelete(obj jsonbody.Object) (auth.DeleteAccountInput, error) {
	var f jsonbody.Fields
	var in auth.DeleteAccountInput
	f.Only("", obj, "password", "challenge_id", "credential")
	if pw, ok := f.String("", obj, "password", false); ok {
		if len(pw) > MaxPasswordFieldBytes || utf8.RuneCountInString(pw) < 1 {
			f.Add("/password", apierrors.ValidationFailed)
		}
		in.Password, in.HasPassword = secret.New(pw), true
	}
	_, hasID := obj["challenge_id"]
	_, hasCred := obj["credential"]
	if hasID || hasCred {
		if in.HasPassword {
			f.Add("/password", apierrors.ValidationFailed)
		}
		in.ChallengeID, in.Credential = challengeAndCredential(&f, obj, assertionCredential)
		in.HasPasskey = true
	}
	if err := f.Err(); err != nil {
		return auth.DeleteAccountInput{}, err
	}
	return in, nil
}

// DeleteAccount implements DELETE /api/client/account (D26; sudo by the
// access matrix): 204, and the session cookie is cleared (every session of
// the user is gone).
func (h *Handlers) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	sess, ok := SessionFrom(r.Context())
	if !ok {
		problem.Write(w, r, h.logger, auth.ErrUnauthorized)
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseAccountDelete(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in.Session, in.Browser, in.Client = sess, presentedBrowser(r), client(r)
	if err := h.svc.DeleteAccount(r.Context(), in); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
