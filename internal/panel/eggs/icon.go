package eggs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/store"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Egg icons (F2-UI-01, TASK-0571). An icon is not a part of the definition:
// setting or removing it changes neither the egg's version nor updated_at.

// ErrNoIcon answers an egg (or a server) without an icon.
var ErrNoIcon = problem.New(apierrors.NotFound, "There is no icon.")

// Icon returns the icon of an egg (admin.eggs.read).
func (s *Service) Icon(ctx context.Context, subj authz.Subject, eggID string) (icon.Icon, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsRead); err != nil {
		return icon.Icon{}, err
	}
	return s.LoadIcon(ctx, s.Pool, eggID)
}

// LoadIcon reads the icon of an egg for a caller that has decided the
// access itself (the server icon falls back to it). Without one it is
// ErrNoIcon.
func (s *Service) LoadIcon(ctx context.Context, dbtx db.DBTX, eggID string) (icon.Icon, error) {
	r, err := store.New(dbtx).GetEggIcon(ctx, eggID)
	if db.IsNoRows(err) {
		return icon.Icon{}, ErrNoIcon
	}
	if err != nil {
		return icon.Icon{}, fmt.Errorf("eggs: icon: %w", err)
	}
	i := icon.Icon{PNG: r.Png, Width: int(r.Width), Height: int(r.Height), UpdatedAt: r.UpdatedAt}
	copy(i.SHA256[:], r.Sha256)
	return i, nil
}

// IconTimes returns when the icon of each egg was last set, in one
// statement; an egg without an icon is absent.
func (s *Service) IconTimes(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]time.Time, error) {
	rows, err := store.New(dbtx).EggIconTimes(ctx, eggIDs)
	if err != nil {
		return nil, fmt.Errorf("eggs: icon times: %w", err)
	}
	out := make(map[string]time.Time, len(rows))
	for _, r := range rows {
		out[r.EggID] = r.UpdatedAt.UTC()
	}
	return out, nil
}

// SetIcon stores the picture body as the egg's icon (admin.eggs.manage).
func (s *Service) SetIcon(ctx context.Context, subj authz.Subject, eggID string, body []byte) (icon.Icon, error) {
	return s.setIcon(ctx, subj, eggID, genactivity.AdminEggIconUpdateProperties{Source: "upload"}, func() (icon.Icon, error) {
		return s.Icons.Upload(ctx, subj.UserID, body)
	})
}

// FetchIcon stores the picture at rawURL as the egg's icon
// (admin.eggs.manage). The URL is neither stored nor logged.
func (s *Service) FetchIcon(ctx context.Context, subj authz.Subject, eggID, rawURL string) (icon.Icon, error) {
	return s.setIcon(ctx, subj, eggID, genactivity.AdminEggIconUpdateProperties{Source: "url"}, func() (icon.Icon, error) {
		return s.Icons.Fetch(ctx, subj.UserID, rawURL)
	})
}

// setIcon makes the icon outside the transaction and stores it under the
// egg's row lock.
func (s *Service) setIcon(ctx context.Context, subj authz.Subject, eggID string, props genactivity.AdminEggIconUpdateProperties, picture func() (icon.Icon, error)) (icon.Icon, error) {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return icon.Icon{}, err
	}
	if _, err := s.Load(ctx, s.Pool, eggID); err != nil {
		return icon.Icon{}, err
	}
	out, err := picture()
	if err != nil {
		return icon.Icon{}, err
	}
	return out, db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		e, err := s.lockForUpdate(ctx, tx, eggID)
		if err != nil {
			return err
		}
		if err := store.New(tx).UpsertEggIcon(ctx, store.UpsertEggIconParams{EggID: e.ID, Png: out.PNG, Sha256: out.SHA256[:],
			Width: int32(out.Width), Height: int32(out.Height), UpdatedAt: out.UpdatedAt}); err != nil { //nolint:gosec // ≤ icon.MaxSide
			return fmt.Errorf("eggs: store icon: %w", err)
		}
		p, err := activity.Properties(props)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggIconUpdate, p, e.ID); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
}

// DeleteIcon removes the icon of an egg (admin.eggs.manage). Without one it
// changes and records nothing.
func (s *Service) DeleteIcon(ctx context.Context, subj authz.Subject, eggID string) error {
	if err := s.check(ctx, subj, permissions.AdminEggsManage); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		e, err := s.lockForUpdate(ctx, tx, eggID)
		if err != nil {
			return err
		}
		n, err := store.New(tx).DeleteEggIcon(ctx, e.ID)
		if err != nil {
			return fmt.Errorf("eggs: delete icon: %w", err)
		}
		if n == 0 {
			return nil
		}
		if err := s.record(ctx, tx, subj, genactivity.AdminEggIconDelete, map[string]any{}, e.ID); err != nil {
			return err
		}
		return s.hook(ctx, tx)
	})
}

// iconDataURI is the icon of an egg as its export files hold it, nil
// without one.
func (s *Service) iconDataURI(ctx context.Context, eggID string) (*string, error) {
	i, err := s.LoadIcon(ctx, s.Pool, eggID)
	if errors.Is(err, ErrNoIcon) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(i.PNG)
	return &uri, nil
}
