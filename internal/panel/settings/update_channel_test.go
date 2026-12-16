package settings_test

import (
	"net/http"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	openapi "github.com/halvo/halvo/gen/openapi"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/app"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/settings"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// TASK-0515: a prerelease install starts on beta and can move to stable
// through the settings service. Starting the panel again keeps that choice.
func TestInitialUpdateChannelSeedsWithoutLocking(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	s := p.App.Settings
	ctx := t.Context()
	assertChannel := func(want, source string) {
		t.Helper()
		v, err := s.Get(ctx, nil, gensettings.UpdateChannel)
		if err != nil || v.Value != want || v.Locked || v.Source != source {
			t.Fatalf("channel = %+v, %v; want %s from %s, unlocked", v, err, want, source)
		}
	}
	if err := s.InitializeUpdateChannel(ctx, "nightly"); err == nil {
		t.Fatal("an unknown channel was accepted")
	}
	assertChannel("stable", settings.SourceDefault)
	if err := s.InitializeUpdateChannel(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	assertChannel("beta", settings.SourceDatabase)
	actor := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
	if _, err := s.Update(ctx, actor, map[string]settings.Change{"update.channel": {Value: "stable"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.InitializeUpdateChannel(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	assertChannel("stable", settings.SourceDatabase)
	if _, err := p.Pool.Exec(ctx, `UPDATE setup.state SET completed_at = $1`, p.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, actor, map[string]settings.Change{"update.channel": {Clear: true}}); err != nil {
		t.Fatal(err)
	}
	if err := s.InitializeUpdateChannel(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	assertChannel("stable", settings.SourceDefault)
}

func TestPrereleasePanelFindsFirstStableReleaseAfterChannelSwitch(t *testing.T) {
	const rc, stable = "1.0.0-rc.1", "1.0.0"
	files := map[string][]byte{}
	for channel, version := range map[string]string{"beta": rc, "stable": stable} {
		manifest := releasetest.Marshal(releasetest.Manifest(version, channel, []byte("package")))
		index := releasetest.Marshal(releasetest.Index(channel, version, paneltest.Epoch, 24*time.Hour, map[string][]byte{version: manifest}))
		for path, data := range map[string][]byte{"/channels/" + channel + ".json": index, "/releases/" + version + "/manifest.json": manifest} {
			files[path], files[path+".sigs"] = data, paneltest.ReleaseKey.Sign(data)
		}
	}
	web := paneltest.NewFakeWeb(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	baseURL := "https://" + web.PublicHost()
	p := paneltest.New(t, paneltest.Options{Updates: app.UpdateOptions{Fetch: web.Config, Installed: rc}})
	s := p.App.Settings
	ctx := t.Context()
	if err := s.InitializeUpdateChannel(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	actor := genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}
	if _, err := s.Update(ctx, actor, map[string]settings.Change{"update.base_url": {Value: baseURL}}); err != nil {
		t.Fatal(err)
	}
	rootSession := p.Login(p.CreateUser("root", true))
	check := func() openapi.UpdateOverview {
		t.Helper()
		if err := p.App.Updates.Check(ctx); err != nil {
			t.Fatal(err)
		}
		res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/updates", Cookie: rootSession})
		if res.Status != http.StatusOK {
			t.Fatalf("updates returned HTTP %d", res.Status)
		}
		var overview openapi.UpdateOverview
		res.JSON(t, &overview)
		return overview
	}
	if beta := check(); beta.Channel != openapi.ReleaseChannelBeta || beta.Index.State != openapi.UpdateIndexFresh || beta.Available != nil {
		t.Fatalf("beta channel offered %v, index state %s", beta.Available, beta.Index.State)
	}
	if _, err := s.Update(ctx, actor, map[string]settings.Change{"update.channel": {Value: "stable"}}); err != nil {
		t.Fatal(err)
	}
	if ga := check(); ga.Channel != openapi.ReleaseChannelStable || ga.Available == nil || ga.Available.Version != stable {
		t.Fatalf("stable channel offered %v, want %s", ga.Available, stable)
	}
}
