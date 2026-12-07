package app

import (
	"context"
	"fmt"
	"net/url"
	"slices"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// reconcilePublicOrigin runs before the app can serve requests or start jobs.
// The ledger survives environment override changes and their removal. Legacy
// bindings come from the previously saved URL, never the proposed new ENV URL.
func (a *App) reconcilePublicOrigin(ctx context.Context, pool *pgxpool.Pool, next *url.URL, dev bool) error {
	return db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := a.Auth.LockPublicOriginChange(ctx, tx); err != nil {
			return err
		}
		var raw string
		err := tx.QueryRow(ctx, `SELECT origin FROM platform.public_origin_state WHERE singleton`).Scan(&raw)
		if db.IsNoRows(err) {
			if err := tx.QueryRow(ctx, `SELECT coalesce(nullif((SELECT value #>> '{}' FROM platform.settings WHERE key='app.public_url'),''),$1)`, next.String()).Scan(&raw); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		old, err := config.CanonicalOrigin(raw)
		if err != nil {
			return err
		}
		legacy, err := url.Parse(raw)
		if err != nil {
			return err
		}
		// A one-time legacy backfill follows the same node -> ordered user
		// -> credential lock order as ordinary mutations. In particular it
		// must not hold a credential while waiting for its user's row.
		var legacyRows bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM infra.nodes WHERE public_key IS NOT NULL AND enrolled_panel_origin='') OR EXISTS(SELECT 1 FROM auth.passkeys WHERE rp_id='')`).Scan(&legacyRows); err != nil {
			return err
		}
		if legacyRows {
			for _, query := range []string{
				`SELECT id FROM infra.nodes ORDER BY id FOR UPDATE`,
				`SELECT id FROM auth.users u WHERE root_admin OR EXISTS(SELECT 1 FROM auth.passkeys p WHERE p.user_id=u.id AND p.rp_id='') ORDER BY id FOR UPDATE`,
			} {
				rows, err := tx.Query(ctx, query)
				if err != nil {
					return err
				}
				for rows.Next() {
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET enrolled_panel_origin=$1 WHERE public_key IS NOT NULL AND enrolled_panel_origin=''`, legacy.Scheme+"://"+legacy.Host); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth.passkeys SET rp_id=$1 WHERE rp_id=''`, old.Hostname()); err != nil {
			return err
		}
		base := &genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
		if err := a.publishPublicOrigin(ctx, tx, base, old, next, nil); err != nil {
			return fmt.Errorf("public URL transition %s -> %s refused; restore HALVO_PUBLIC_URL to %s (or undo its removal), start with that origin, upgrade enrolled daemons and register root login fallbacks before retrying: %w", old, next, old, err)
		}
		return a.Settings.InitializePublicURLInTx(ctx, tx, next, dev)
	})
}

func (a *App) guardPublicOrigin(ctx context.Context, tx pgx.Tx, base *genactivity.Event, values map[gensettings.Key]any, fallback *url.URL, dev bool) error {
	raw, present := values[gensettings.AppPublicUrl]
	if !present {
		return nil
	}
	if err := a.Auth.LockPublicOriginChange(ctx, tx); err != nil {
		return err
	}
	old, err := a.Settings.PublicURL(ctx, tx, fallback, dev)
	if err != nil {
		return err
	}
	next, err := config.PublicURL(raw.(string), false)
	if err != nil {
		return err
	}
	var passwordLogin *bool
	if v, ok := values[gensettings.AuthPasswordLogin]; ok {
		b := v.(string) != "disabled"
		passwordLogin = &b
	}
	return a.publishPublicOrigin(ctx, tx, base, old, next, passwordLogin)
}

// publishPublicOrigin is the single D58 transition for startup and API writes.
// The caller holds the login-method lock before node/user/settings row locks.
func (a *App) publishPublicOrigin(ctx context.Context, tx pgx.Tx, base *genactivity.Event, old, next *url.URL, passwordLogin *bool) error {
	changed := old.String() != next.String()
	origins := map[string]bool{old.String(): true, next.String(): true}
	previous := old.String()
	if !changed {
		previous = ""
		err := tx.QueryRow(ctx, `SELECT previous_origin FROM platform.public_origin_state WHERE singleton`).Scan(&previous)
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		if previous != "" {
			u, err := config.CanonicalOrigin(previous)
			if err != nil {
				return err
			}
			origins[u.String()] = true
		}
	}
	query := `SELECT public_key IS NOT NULL,supports_panel_origins,enrolled_panel_origin FROM infra.nodes ORDER BY id`
	if changed {
		query += " FOR UPDATE"
	}
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return err
	}
	missing := false
	for rows.Next() {
		var enrolled, capable bool
		var origin string
		if err := rows.Scan(&enrolled, &capable, &origin); err != nil {
			rows.Close()
			return err
		}
		if enrolled {
			if !capable {
				missing = true
			}
			u, err := config.CanonicalOrigin(origin)
			if err != nil {
				rows.Close()
				return fmt.Errorf("app: invalid enrolled panel origin: %w", err)
			}
			origins[u.String()] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if changed && missing {
		return problem.New(apierrors.NodeCapabilityMissing, "Upgrade every enrolled daemon and wait for its Hello before changing the public URL.")
	}
	if len(origins) > 16 {
		return problem.New(apierrors.SettingInvalid, "Re-point existing nodes before adding another public origin (maximum 16).")
	}
	if changed && old.Hostname() != next.Hostname() {
		if err := a.Auth.CheckPublicOriginChange(ctx, tx, next, passwordLogin); err != nil {
			return err
		}
	}
	var affected int64
	if changed {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth.passkeys WHERE rp_id<>$1`, next.Hostname()).Scan(&affected); err != nil {
			return err
		}
	}
	var stored []string
	rows, err = tx.Query(ctx, `SELECT origin FROM infra.panel_origins ORDER BY origin`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var origin string
		if err := rows.Scan(&origin); err != nil {
			rows.Close()
			return err
		}
		stored = append(stored, origin)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	desired := make([]string, 0, len(origins))
	for origin := range origins {
		desired = append(desired, origin)
	}
	slices.Sort(desired)
	if !slices.Equal(stored, desired) {
		if _, err := tx.Exec(ctx, `DELETE FROM infra.panel_origins`); err != nil {
			return err
		}
		for _, origin := range desired {
			if _, err := tx.Exec(ctx, `INSERT INTO infra.panel_origins(origin) VALUES($1)`, origin); err != nil {
				return err
			}
		}
		if err := nodesettings.BumpAllTx(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform.public_origin_state(singleton,origin,previous_origin) VALUES(true,$1,$2) ON CONFLICT(singleton) DO UPDATE SET origin=excluded.origin,previous_origin=excluded.previous_origin`, next.String(), previous); err != nil {
		return err
	}
	// Fresh wizard writes retain D47's event-free-until-complete behavior.
	if changed && base != nil {
		props, err := activity.Properties(genactivity.AdminPublicUrlChangeProperties{OldOrigin: old.String(), NewOrigin: next.String(), AffectedPasskeys: affected})
		if err != nil {
			return err
		}
		ev := *base
		ev.Name = genactivity.AdminPublicUrlChange
		ev.Properties = props
		return a.Recorder.Record(ctx, tx, ev)
	}
	return nil
}
