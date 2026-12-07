package platform

import (
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/api"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/store"
)

func TestReviewPublicURLSettingsDurableBeforeAcknowledgement(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	origins, err := api.NewOriginSet("https://old.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &nodeSettingsController{db: db, guard: &network.Guard{}, origins: origins, locked: true}
	next := &daemonv1.NodeSettings{SettingsRevision: 2, ReservedSharedCores: 1, MemoryReserveMib: 512, PanelOrigins: []string{"https://old.example", "https://new.example"}}
	// A missing firewall backend must not discard the authenticated browser
	// security field, including under --no-remote-settings.
	_, _ = c.Apply(t.Context(), next)
	saved, err := db.NodeSettings(t.Context())
	if err != nil || !origins.Allows("https://new.example") || len(saved.GetPanelOrigins()) != 2 {
		t.Fatalf("origin update lost: %v %v", saved, err)
	}
	_, _ = c.Apply(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 1, PanelOrigins: []string{"https://stale.example"}})
	if origins.Allows("https://stale.example") || !origins.Allows("https://new.example") {
		t.Fatal("stale revision replaced origin allowlist")
	}
	_, err = c.Apply(t.Context(), &daemonv1.NodeSettings{SettingsRevision: 3, PanelOrigins: []string{"https://2130706433"}})
	if err == nil || !origins.Allows("https://new.example") {
		t.Fatal("malformed update changed origin allowlist")
	}
}
