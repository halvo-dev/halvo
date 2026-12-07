package activity_test

import (
	"context"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
)

// D58/R2: a committed transition records only canonical origins and its
// affected credential count, with the normal settings event in the same tx.
func TestPublicOriginSecurityEvent(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	old := p.App.Infra.PanelOrigin()
	base := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
	if _, err := p.App.Settings.Update(ctx, base, map[string]settings.Change{"app.public_url": {Value: "https://NEW.example.com:443/"}}); err != nil {
		t.Fatal(err)
	}
	activitytest.AssertOne(t, p.Pool, genactivity.AdminPublicUrlChange, activitytest.Actor(genactivity.SystemActor, ""), activitytest.Props(map[string]any{"old_origin": old, "new_origin": "https://new.example.com", "affected_passkeys": int64(0)}))
	activitytest.AssertOne(t, p.Pool, genactivity.AdminSettingsUpdate, activitytest.Props(map[string]any{"changed": []string{"app.public_url"}}))
	if _, err := p.App.Settings.Update(ctx, base, map[string]settings.Change{"app.public_url": {Value: "https://2130706433"}}); err == nil {
		t.Fatal("accepted ambiguous origin")
	}
	if n := activitytest.Count(t, p.Pool, genactivity.AdminPublicUrlChange); n != 1 {
		t.Fatalf("refused update recorded a change: %d", n)
	}
}
