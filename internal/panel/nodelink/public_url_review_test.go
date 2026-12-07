package nodelink_test

import (
	"context"
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// Review R1: the panel half of the real link-client reproduction. The
// daemon's exact enrolled-origin authentication check must remain valid.
func TestReviewPublicURLKeepsEnrolledNodeIdentity(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("origin-transition")
	before := d.MustHello(t).GetPanelOrigin()
	if _, err := p.App.Settings.Update(context.Background(), activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if got := d.MustHello(t).GetPanelOrigin(); got != before {
		t.Fatalf("existing daemon would permanently reject Hello: enrolled %q, received %q", before, got)
	}
}

func TestReviewPublicURLRefusesLegacyNodeAndPublishesOrigins(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	d := p.EnrollNode("legacy-transition")
	old := d.MustHello(t).PanelOrigin
	if _, err := p.Pool.Exec(ctx, `UPDATE infra.nodes SET supports_panel_origins=false WHERE id=$1`, d.NodeID); err != nil {
		t.Fatal(err)
	}
	change := map[string]settings.Change{"app.public_url": {Value: "https://new.example.com"}}
	if _, err := p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, change); err == nil {
		t.Fatal("legacy node was silently cut off")
	}
	if got := p.App.Infra.PanelOrigin(); got != old {
		t.Fatalf("refused transition changed origin: %q", got)
	}
	d.MustHello(t)
	if _, err := p.App.Settings.Update(ctx, activity.Event{Actor: activity.Actor{Kind: activity.SystemActor}}, change); err != nil {
		t.Fatal(err)
	}
	hello := d.MustHello(t)
	if hello.PanelOrigin != old {
		t.Fatal("enrolled identity changed")
	}
	origins := hello.GetNodeSettings().GetPanelOrigins()
	if !slices.Contains(origins, old) || !slices.Contains(origins, "https://new.example.com") {
		t.Fatalf("missing old/current browser origins: %v", origins)
	}
	if hello.GetNodeSettings().GetSettingsRevision() == 0 {
		t.Fatal("unrevisioned origin snapshot")
	}
}
