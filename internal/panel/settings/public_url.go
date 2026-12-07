package settings

import (
	"context"
	"encoding/json"
	"net/url"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

func parsePublicURL(raw string, dev bool) (*url.URL, error) {
	return config.PublicURL(raw, dev)
}

// InitializePublicURL seeds the installer's initial URL once, without an
// environment lock. It never replaces an existing database value (D56).
// Dev HTTP URLs stay bootstrap-only and cannot enter the HTTPS setting.
func (s *Service) InitializePublicURL(ctx context.Context, initial *url.URL, dev bool) error {
	return s.InitializePublicURLInTx(ctx, s.pool, initial, dev)
}

// InitializePublicURLInTx seeds only after startup's transition gates pass.
func (s *Service) InitializePublicURLInTx(ctx context.Context, q db.DBTX, initial *url.URL, dev bool) error {
	if initial == nil || initial.Scheme == "http" && dev {
		return nil
	}
	u, err := parsePublicURL(initial.String(), false)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(u.String())
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO platform.settings (key, value, updated_at)
		VALUES ('app.public_url', $1, $2) ON CONFLICT (key) DO NOTHING`, raw, s.clock.Now())
	return err
}

// RequestedPublicURL resolves the DB value and process environment overlay.
// fallback is the uncommitted installer candidate when no value exists.
func (s *Service) RequestedPublicURL(ctx context.Context, q db.DBTX, fallback *url.URL, dev bool) (*url.URL, error) {
	v, err := s.Get(ctx, q, gensettings.AppPublicUrl)
	if err != nil {
		return nil, err
	}
	raw, _ := v.Value.(string)
	if raw == "" && fallback != nil {
		return parsePublicURL(fallback.String(), dev)
	}
	return parsePublicURL(raw, dev && v.Locked)
}

// PublicURL returns the last accepted effective origin. Startup and API writes
// publish it transactionally after the D58 guards. Reading the requested value
// first keeps invalid/unavailable settings fail-closed, including before setup.
func (s *Service) PublicURL(ctx context.Context, q db.DBTX, fallback *url.URL, dev bool) (*url.URL, error) {
	requested, err := s.RequestedPublicURL(ctx, q, fallback, dev)
	if err != nil {
		return nil, err
	}
	if q == nil {
		q = s.pool
	}
	var raw string
	err = q.QueryRow(ctx, `SELECT origin FROM platform.public_origin_state WHERE singleton`).Scan(&raw)
	if db.IsNoRows(err) {
		return requested, nil
	}
	if err != nil {
		return nil, err
	}
	return parsePublicURL(raw, dev)
}
