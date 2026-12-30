package bridge

import (
	"context"
	"fmt"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/compat/core"
)

// PanelSettings reads the settings of the bridge from those of the panel.
type PanelSettings struct{ core.PanelSettings }

// Open is compat.enabled together with compat.websocket.enabled.
func (p PanelSettings) Open(ctx context.Context) (bool, error) {
	enabled, err := p.Enabled(ctx)
	if err != nil || !enabled {
		return false, err
	}
	on, err := p.Service.Bool(ctx, nil, gensettings.CompatWebsocketEnabled)
	if err != nil {
		return false, fmt.Errorf("compat: %w", err)
	}
	return on, nil
}
