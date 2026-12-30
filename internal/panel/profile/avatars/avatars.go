// Package avatars serves the pictures of users (F2-UI-02; SPEC-0009 D102,
// D104; TASK-0548): the one a user uploaded, or the one of the outside service
// the admin turned on. With neither, which is the default, there is no picture,
// the web app shows initials and nothing leaves the panel.
//
// A browser never contacts the outside service: the panel fetches the picture,
// decodes and encodes it again and serves it itself (proxy.go). An upload goes
// through the same processor as a server icon (platform/icon, S-07).
//
// A read model carries the address of a picture only for a viewer who may see
// it, and the picture itself answers by the same rule: both come from the one
// query VisibleUsers. The address holds a random ID, never the user ID, because
// the lists of a server must not name users (SPEC-0005 D52, SPEC-0008 D4).
package avatars

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/profile/avatars/store"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// Values of app.avatars.provider. With initials the panel has no picture.
const (
	Initials  = "initials"
	Gravatar  = "gravatar"
	UIAvatars = "uiavatars"
)

// providerVersions are the versions in the address of a service's picture. They
// differ per service, so a change of app.avatars.provider shows at once. They
// say nothing about the user: a version made from the email address would tell
// it to everybody who may see the picture. That is why a browser can show the
// picture of the former address for up to a day after a change of the email.
var providerVersions = map[string]string{Gravatar: "00000001", UIAvatars: "00000002"}

var (
	// ErrNotFound answers an unknown avatar ID, a user the viewer may not
	// see and a user without a picture alike.
	ErrNotFound = problem.New(apierrors.NotFound, "No such avatar.")
	// ErrInvalid refuses an uploaded picture for every reason icon.ErrInvalid
	// has.
	ErrInvalid = problem.New(apierrors.AvatarInvalid, "The image must be a PNG, JPEG, GIF or WebP within the size and dimension limits.")
	// ErrUploadsOff answers an upload while app.avatars.upload is off.
	ErrUploadsOff = problem.New(apierrors.IntegrationDisabled, "Uploading an avatar is turned off on this panel.")
)

// Settings reads the two settings (settings.Service).
type Settings interface {
	Bool(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (bool, error)
	String(ctx context.Context, dbtx db.DBTX, k gensettings.Key) (string, error)
}

// Config are the dependencies of Service.
type Config struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	Logger   *slog.Logger
	Auth     *auth.Service
	Authz    *authz.Authorizer
	Settings Settings
	Icons    *icon.Service
	// Public configures the client of the outside services.
	Public safehttp.PublicConfig
}

// Service serves and stores the pictures.
type Service struct {
	cfg   Config
	proxy *proxy
}

// New returns the service.
func New(cfg Config) (*Service, error) {
	if cfg.Pool == nil || cfg.Clock == nil || cfg.Auth == nil || cfg.Authz == nil || cfg.Settings == nil || cfg.Icons == nil {
		return nil, errors.New("avatars: missing dependency")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	p, err := newProxy(cfg)
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, proxy: p}, nil
}

// source is where pictures come from, as the settings say.
type source struct {
	provider string
	uploads  bool
}

func (s source) none() bool { return !s.uploads && providerVersions[s.provider] == "" }

func (s *Service) source(ctx context.Context) (source, error) {
	uploads, err := s.UploadEnabled(ctx)
	if err != nil {
		return source{}, err
	}
	provider, err := s.cfg.Settings.String(ctx, nil, gensettings.AppAvatarsProvider)
	return source{provider: provider, uploads: uploads}, err
}

// address is where the picture of u is, or empty without one.
func (s source) address(u store.VisibleUsersRow) string {
	if s.uploads && u.Version != nil {
		return address(u.AvatarID, *u.Version)
	}
	if v := providerVersions[s.provider]; v != "" {
		return address(u.AvatarID, v)
	}
	return ""
}

func address(avatarID, version string) string {
	return "/api/client/avatars/" + avatarID + "?v=" + version
}

// visible returns those of the users whose picture viewer may see. A serverID
// limits what the viewer sees as a member to that server.
func (s *Service) visible(ctx context.Context, viewer authz.Subject, serverID string, p store.VisibleUsersParams) ([]store.VisibleUsersRow, error) {
	p.ViewerID = viewer.UserID
	if serverID != "" {
		p.ServerID = &serverID
	}
	err := s.cfg.Authz.CheckAdminNode(ctx, viewer, permissions.AdminUsersRead, "")
	if err != nil && !errors.Is(err, authz.ErrDenied) && !errors.Is(err, authz.ErrOtherNode) {
		return nil, fmt.Errorf("avatars: who may see them: %w", err)
	}
	p.Everybody = err == nil
	rows, err := store.New(s.cfg.Pool).VisibleUsers(ctx, p)
	if err != nil {
		return nil, fmt.Errorf("avatars: users: %w", err)
	}
	return rows, nil
}

// Addresses returns the address of the picture of every user in userIDs that
// has one and whom viewer may see (AvatarUrl). In a list of one server,
// serverID names it: a membership elsewhere does not show anybody there.
func (s *Service) Addresses(ctx context.Context, viewer authz.Subject, serverID string, userIDs []string) (map[string]string, error) {
	if len(userIDs) == 0 {
		return map[string]string{}, nil
	}
	src, err := s.source(ctx)
	if err != nil || src.none() {
		return map[string]string{}, err
	}
	rows, err := s.visible(ctx, viewer, serverID, store.VisibleUsersParams{UserIds: userIDs})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, u := range rows {
		if a := src.address(u); a != "" {
			out[u.ID] = a
		}
	}
	return out, nil
}

// Uploaded reports which of the users have an uploaded picture, also while
// uploads are off and another picture shows.
func (s *Service) Uploaded(ctx context.Context, userIDs ...string) (map[string]bool, error) {
	ids, err := store.New(s.cfg.Pool).UsersWithAvatar(ctx, userIDs)
	if err != nil {
		return nil, fmt.Errorf("avatars: uploaded: %w", err)
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// Stored returns the picture the user uploaded, also while uploads are off, and
// whether there is one. The caller answers for who may have it: the export of
// an account checks that itself.
func (s *Service) Stored(ctx context.Context, userID string) (icon.Icon, bool, error) {
	i, err := s.uploaded(ctx, userID)
	if db.IsNoRows(err) {
		return icon.Icon{}, false, nil
	}
	return i, err == nil, err
}

// UploadEnabled reports whether users may upload a picture.
func (s *Service) UploadEnabled(ctx context.Context) (bool, error) {
	return s.cfg.Settings.Bool(ctx, nil, gensettings.AppAvatarsUpload)
}

var idPattern = regexp.MustCompile(`^avt_[0-9a-z]{26}$`)

// Picture returns the picture behind an avatar ID: the uploaded one while
// uploads are on, else the one of the outside service. Everything that keeps it
// from viewer is ErrNotFound.
func (s *Service) Picture(ctx context.Context, viewer authz.Subject, avatarID string) (icon.Icon, error) {
	if !idPattern.MatchString(avatarID) {
		return icon.Icon{}, ErrNotFound
	}
	src, err := s.source(ctx)
	if err != nil {
		return icon.Icon{}, err
	}
	if src.none() {
		return icon.Icon{}, ErrNotFound
	}
	rows, err := s.visible(ctx, viewer, "", store.VisibleUsersParams{AvatarIds: []string{avatarID}})
	if err != nil {
		return icon.Icon{}, err
	}
	if len(rows) == 0 {
		return icon.Icon{}, ErrNotFound
	}
	u := rows[0]
	if src.uploads && u.Version != nil {
		i, err := s.uploaded(ctx, u.ID)
		if !db.IsNoRows(err) { // else removed a moment ago
			return i, err
		}
	}
	raw := providerURL(src.provider, u)
	if raw == "" {
		return icon.Icon{}, ErrNotFound
	}
	return s.proxy.get(ctx, src.provider, raw)
}

func (s *Service) uploaded(ctx context.Context, userID string) (icon.Icon, error) {
	r, err := store.New(s.cfg.Pool).GetAvatar(ctx, userID)
	if err != nil {
		return icon.Icon{}, fmt.Errorf("avatars: picture: %w", err)
	}
	i := icon.Icon{PNG: r.Png, Width: int(r.Width), Height: int(r.Height), UpdatedAt: r.UpdatedAt}
	copy(i.SHA256[:], r.Sha256)
	return i, nil
}

// providerURL is the address of a user's picture at the outside service.
// Gravatar gets the SHA-256 of the email address, UI Avatars two letters and a
// color; neither ever gets the address or the name.
func providerURL(provider string, u store.VisibleUsersRow) string {
	switch provider {
	case Gravatar:
		return "https://gravatar.com/avatar/" + hexSHA256(strings.ToLower(strings.TrimSpace(u.Email))) + "?s=256&d=404"
	case UIAvatars:
		q := url.Values{"name": {initials(u.Username)}, "size": {"256"}, "format": {"png"}, "background": {hexSHA256(u.ID)[:6]}, "color": {"ffffff"}}
		return "https://ui-avatars.com/api/?" + q.Encode()
	}
	return ""
}

func hexSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

var separators = regexp.MustCompile(`[._\-+\s]+`)

// initials returns the letters the web app shows for a username without a
// picture (avatarInitials in components/avatar.tsx).
func initials(name string) string {
	name, _, _ = strings.Cut(name, "@")
	parts := strings.FieldsFunc(separators.ReplaceAllString(name, " "), func(r rune) bool { return r == ' ' })
	var letters []rune
	switch len(parts) {
	case 0:
		return "?"
	case 1:
		letters = []rune(parts[0])
	default:
		letters = []rune{[]rune(parts[0])[0], []rune(parts[1])[0]}
	}
	letters = []rune(strings.ToUpper(string(letters[:min(len(letters), 2)])))
	return string(letters[:min(len(letters), 2)])
}

// uploadError is the error of package icon as the avatar operations answer it:
// icon_invalid is avatar_invalid here.
func uploadError(err error) error {
	if errors.Is(err, icon.ErrInvalid) {
		return ErrInvalid
	}
	return err
}

// CheckUpload is ErrUploadsOff while users may not upload a picture.
func (s *Service) CheckUpload(ctx context.Context) error {
	on, err := s.UploadEnabled(ctx)
	if err == nil && !on {
		err = ErrUploadsOff
	}
	return err
}

// ReadBody reads the picture that userID uploads. It shares the places of the
// other pictures (icon.Service.ReadBody). The caller has checked CheckUpload
// before, and calls done when the picture is stored.
func (s *Service) ReadBody(r *http.Request, userID string) (body []byte, done func(), err error) {
	body, done, err = s.cfg.Icons.ReadBody(r, userID)
	return body, done, uploadError(err)
}

// Upload stores body as the picture of the session's user, records
// account:avatar.update and returns the new address. The picture is decoded
// outside the transaction, so no row is locked meanwhile.
func (s *Service) Upload(ctx context.Context, sess auth.Session, c auth.Client, body []byte) (string, error) {
	if err := s.CheckUpload(ctx); err != nil {
		return "", err
	}
	i, err := s.cfg.Icons.Upload(ctx, sess.User.ID, body)
	if err != nil {
		return "", uploadError(err)
	}
	version := newVersion()
	var avatarID string
	err = s.cfg.Auth.ChangeOwnAccount(ctx, sess, c, func(tx pgx.Tx, _ time.Time) (genactivity.Name, error) {
		var err error
		if avatarID, err = store.New(tx).PutAvatar(ctx, store.PutAvatarParams{UserID: sess.User.ID, Png: i.PNG, Sha256: i.SHA256[:],
			Width: int32(i.Width), Height: int32(i.Height), Version: version, UpdatedAt: i.UpdatedAt}); err != nil { //nolint:gosec // ≤ icon.MaxSide
			return "", fmt.Errorf("avatars: store: %w", err)
		}
		return genactivity.AccountAvatarUpdate, nil
	})
	return address(avatarID, version), err
}

// newVersion is random, so it changes with every upload and says nothing about
// the user or the picture.
func newVersion() string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return hex.EncodeToString(b[:])
}

// Delete removes the uploaded picture of the session's user, also while uploads
// are off, and records account:avatar.delete if there was one.
func (s *Service) Delete(ctx context.Context, sess auth.Session, c auth.Client) error {
	return s.cfg.Auth.ChangeOwnAccount(ctx, sess, c, func(tx pgx.Tx, _ time.Time) (genactivity.Name, error) {
		removed, err := s.Remove(ctx, tx, sess.User.ID)
		if err != nil || !removed {
			return "", err
		}
		return genactivity.AccountAvatarDelete, nil
	})
}

// Remove deletes the uploaded picture of a user in the caller's transaction,
// which decided that it may, and reports whether there was one.
func (s *Service) Remove(ctx context.Context, tx pgx.Tx, userID string) (bool, error) {
	n, err := store.New(tx).DeleteAvatar(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("avatars: delete: %w", err)
	}
	return n > 0, nil
}
