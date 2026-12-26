package servers

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Server icons (F2-UI-01, TASK-0571): panel data only, so they need no node
// and stay allowed during a transfer and while the node is in maintenance.

// Icon returns the server's own icon, else its egg's (server.details.read);
// eggs.ErrNoIcon without either.
func (s *Service) Icon(ctx context.Context, subj authz.Subject, serverID string) (icon.Icon, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return icon.Icon{}, err
	}
	r, err := store.New(s.Pool).GetServerIcon(ctx, srv.ID)
	if db.IsNoRows(err) {
		return s.Eggs.LoadIcon(ctx, s.Pool, srv.EggID)
	}
	if err != nil {
		return icon.Icon{}, dbErr("icon", err)
	}
	i := icon.Icon{PNG: r.Png, Width: int(r.Width), Height: int(r.Height), UpdatedAt: r.UpdatedAt}
	copy(i.SHA256[:], r.Sha256)
	return i, nil
}

// effectiveIcon is when the icon that Icon returns was last set: own, else
// the time of the egg in eggIcons, else nil.
func effectiveIcon(own *time.Time, eggIcons map[string]time.Time, eggID string) *time.Time {
	if own != nil {
		return own
	}
	if t, ok := eggIcons[eggID]; ok {
		return &t
	}
	return nil
}

// SetIcon stores the picture body as the server's icon
// (server.settings.change_icon).
func (s *Service) SetIcon(ctx context.Context, subj authz.Subject, serverID string, body []byte) (icon.Icon, error) {
	return s.setIcon(ctx, subj, serverID, genactivity.ServerSettingsIconUpdateProperties{Source: "upload"}, func() (icon.Icon, error) {
		return s.Icons.Process(ctx, body)
	})
}

// FetchIcon stores the picture at rawURL as the server's icon
// (server.settings.change_icon). The URL is neither stored nor logged.
func (s *Service) FetchIcon(ctx context.Context, subj authz.Subject, serverID, rawURL string) (icon.Icon, error) {
	return s.setIcon(ctx, subj, serverID, genactivity.ServerSettingsIconUpdateProperties{Source: "url"}, func() (icon.Icon, error) {
		return s.Icons.Fetch(ctx, subj.UserID, rawURL)
	})
}

// setIcon makes the icon outside the transaction, so no row is locked while
// a picture is fetched or decoded, and decides again on the locked row.
func (s *Service) setIcon(ctx context.Context, subj authz.Subject, serverID string, props genactivity.ServerSettingsIconUpdateProperties, picture func() (icon.Icon, error)) (icon.Icon, error) {
	if err := s.iconChange(ctx, subj, serverID); err != nil {
		return icon.Icon{}, err
	}
	out, err := picture()
	if err != nil {
		return icon.Icon{}, err
	}
	return out, s.changeIcon(ctx, subj, serverID, func(tx pgx.Tx, cur Server) error {
		if err := store.New(tx).UpsertServerIcon(ctx, store.UpsertServerIconParams{ServerID: cur.ID, Png: out.PNG, Sha256: out.SHA256[:],
			Width: int32(out.Width), Height: int32(out.Height), UpdatedAt: out.UpdatedAt}); err != nil { //nolint:gosec // ≤ icon.MaxSide
			return dbErr("store icon", err)
		}
		p, err := activity.Properties(props)
		if err != nil {
			return err
		}
		return s.recordServer(ctx, tx, subj, cur, genactivity.ServerSettingsIconUpdate, p)
	})
}

// DeleteIcon removes the server's own icon (server.settings.change_icon);
// the egg's shows again. Without one it changes and records nothing.
func (s *Service) DeleteIcon(ctx context.Context, subj authz.Subject, serverID string) error {
	if err := s.iconChange(ctx, subj, serverID); err != nil {
		return err
	}
	return s.changeIcon(ctx, subj, serverID, func(tx pgx.Tx, cur Server) error {
		n, err := store.New(tx).DeleteServerIcon(ctx, cur.ID)
		if err != nil {
			return dbErr("delete icon", err)
		}
		if n == 0 {
			return nil
		}
		return s.recordServer(ctx, tx, subj, cur, genactivity.ServerSettingsIconDelete, map[string]any{})
	})
}

// iconChange decides a change of the server's icon before any work.
func (s *Service) iconChange(ctx context.Context, subj authz.Subject, serverID string) error {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerSettingsChangeIcon); err != nil {
		return err
	}
	return notRestoring(ctx, s.Pool, srv.ID)
}

// changeIcon runs change on the locked server after deciding again with
// fresh grants (S-01, S-03).
func (s *Service) changeIcon(ctx context.Context, subj authz.Subject, serverID string, change func(tx pgx.Tx, cur Server) error) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		cur, err := s.lockSubuserServer(ctx, tx, serverID)
		if err != nil {
			return err
		}
		if err := s.recheckClient(ctx, tx, subj, cur, permissions.ServerSettingsChangeIcon); err != nil {
			return err
		}
		if err := notRestoring(ctx, tx, cur.ID); err != nil {
			return err
		}
		if err := change(tx, cur); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// notRestoring answers 409 server_restoring while the server restores.
// Unlike restoreConflict it lets a transfer pass: the contract allows the
// icon operations during one.
func notRestoring(ctx context.Context, q db.DBTX, serverID string) error {
	var restoring bool
	if err := q.QueryRow(ctx, `SELECT restore_state IS NOT NULL FROM servers.servers WHERE id = $1`, serverID).Scan(&restoring); err != nil {
		if db.IsNoRows(err) {
			return errNotFound
		}
		return dbErr("restore state", err)
	}
	if restoring {
		return problem.New(apierrors.ServerRestoring, "The server is restoring.")
	}
	return nil
}
