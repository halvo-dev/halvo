package core

import (
	"context"
	"fmt"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/settings"
)

// PanelSettings reads the settings of D37 from the panel's settings.
type PanelSettings struct{ Service *settings.Service }

// Enabled is compat.enabled.
func (p PanelSettings) Enabled(ctx context.Context) (bool, error) {
	on, err := p.Service.Bool(ctx, nil, gensettings.CompatEnabled)
	if err != nil {
		return false, fmt.Errorf("compat: %w", err)
	}
	return on, nil
}

// Origins is compat.cors_origins.
func (p PanelSettings) Origins(ctx context.Context) ([]string, error) {
	value, err := p.Service.String(ctx, nil, gensettings.CompatCorsOrigins)
	if err != nil {
		return nil, fmt.Errorf("compat: %w", err)
	}
	origins, err := settings.ParseOriginList(value, 0)
	if err != nil {
		return nil, fmt.Errorf("compat: %w", err)
	}
	return origins, nil
}

// RateLimit is the limit of requests per minute that a key has on the client
// or on the application API, natively and here.
func (p PanelSettings) RateLimit(ctx context.Context, client bool) (int, error) {
	setting := gensettings.ApiRateLimitApplication
	if client {
		setting = gensettings.ApiRateLimitClient
	}
	limit, err := p.Service.Int(ctx, nil, setting)
	if err != nil {
		return 0, fmt.Errorf("compat: %w", err)
	}
	return int(limit), nil
}
