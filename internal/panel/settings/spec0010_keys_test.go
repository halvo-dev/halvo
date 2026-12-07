package settings_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/keys"
	"github.com/halvo/halvo/internal/panel/settings"
)

// spec0010Keys are the settings keys of SPEC-0010 D18 in the store (D49:
// app.logo and app.favicon are branding rows, health.token a row of
// TASK-0093) with an environment value of each.
var spec0010Keys = map[gensettings.Key]string{
	gensettings.AppName:                    "Meine Spielserver",
	gensettings.AppDebug:                   "true",
	gensettings.AppUnits:                   "decimal",
	gensettings.AppDefaultNavigation:       "top",
	gensettings.AppDefaultConsoleFont:      "fira_code",
	gensettings.SecurityTrustedProxies:     "10.0.0.0/8, 2001:db8::/32",
	gensettings.SecurityEdge:               "cloudflare",
	gensettings.ApiRateLimitClient:         "100",
	gensettings.ApiRateLimitApplication:    "200",
	gensettings.ApiRateLimitSession:        "300",
	gensettings.DaemonConnectTimeout:       "7",
	gensettings.DaemonRequestTimeout:       "90",
	gensettings.ServersDescriptionEditable: "false",
	gensettings.BackupsThrottleLimit:       "5",
	gensettings.BackupsThrottlePeriod:      "120",
	gensettings.LogsRetentionDays:          "30",
}

// SPEC-0010 AC-03, D18 (SPEC-0008 D20): every D18 key is in the catalog
// with its HALVO_* variable, and a value from the environment locks it; an
// invalid environment value (a trusted-proxy list that is no cidr_list)
// keeps the panel from starting.
// AC: SPEC-0010 AC-03
func TestSPEC0010SettingsKeysAndEnvironmentLocks(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	master, err := keys.LoadMasterKey(p.KeyPath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for k, v := range spec0010Keys {
		d, ok := gensettings.Describe(k)
		if !ok || d.Env != "HALVO_"+strings.ToUpper(strings.NewReplacer(".", "_").Replace(string(k))) {
			t.Fatalf("%s: not in the catalog with its variable (%+v)", k, d)
		}
		env[d.Env] = v
	}
	rec := activity.NewRecorder(p.Clock)
	s, err := settings.New(p.Pool, p.Clock, master, func(k string) string { return env[k] }, rec)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	locked := 0
	for _, v := range list {
		if _, ours := spec0010Keys[v.Key]; ours {
			if !v.Locked || v.Source != settings.SourceEnvironment {
				t.Errorf("%s: %+v, want an environment lock", v.Key, v)
			}
			locked++
		}
	}
	if locked != len(spec0010Keys) {
		t.Fatalf("%d of %d keys listed", locked, len(spec0010Keys))
	}
	for _, bad := range []string{"10.0.0.1", "10.0.0.0/8, nonsense", strings.Repeat("10.0.0.0/8,", 64) + "10.0.0.0/8"} {
		if _, err := settings.New(p.Pool, p.Clock, master, func(k string) string {
			if k == "HALVO_SECURITY_TRUSTED_PROXIES" {
				return bad
			}
			return ""
		}, rec); err == nil {
			t.Errorf("trusted proxies %q accepted from the environment", bad)
		}
	}
}

// SPEC-0010 D18 (TASK-0092): the backup throttle comes from the settings
// store; a change applies to the next backup without a restart.
func TestBackupThrottleFromTheSettingsStore(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	read := func() (int, time.Duration) {
		t.Helper()
		limit, period, err := p.App.Backups.ThrottleSettings(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return limit, period
	}
	if l, per := read(); l != 2 || per != 10*time.Minute {
		t.Fatalf("defaults %d %s", l, per)
	}
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"backups.throttle_limit": {Value: json.Number("7")}, "backups.throttle_period": {Value: json.Number("0")},
	}); err != nil {
		t.Fatal(err)
	}
	if l, per := read(); l != 7 || per != 0 {
		t.Fatalf("stored %d %s", l, per)
	}
}

// ParseCIDRList is the cidr_list format of security.trusted_proxies.
func TestParseCIDRList(t *testing.T) {
	got, err := settings.ParseCIDRList(" 10.1.2.3/8 ,2001:db8::1/32,::ffff:192.0.2.0/120", 64)
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("192.0.2.0/24")}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := settings.ParseCIDRList("  ", 64); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"10.0.0.0/8,", "fe80::1%eth0/64", "10.0.0.0/33", "10.0.0.0/8,10.0.0.0/8,10.0.0.0/8"} {
		if _, err := settings.ParseCIDRList(bad, 2); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// SPEC-0010 D18, P-BASE-04 (TASK-0092): servers.description_editable
// false refuses a description change on the client route (403); renames
// and an unchanged description still pass.
func TestServersDescriptionEditable(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	root := p.CreateUser("root", true)
	owner := p.CreateUser("owner", false)
	d := p.EnrollNode("node")
	d.MustHello(t)
	srv, _ := p.CreateServer(p.Login(root), d.NodeID, owner.ID)
	cookie := p.Login(owner)
	patch := func(body map[string]any) paneltest.Response {
		t.Helper()
		return p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/client/servers/" + srv + "/settings", Cookie: cookie, Body: body})
	}
	if res := patch(map[string]any{"description": "Mein Server"}); res.Status != http.StatusOK {
		t.Fatalf("editable: %d %s", res.Status, res.Body)
	}
	if _, err := p.App.Settings.Update(ctx, genactivity.Event{Actor: genactivity.Actor{Kind: genactivity.SystemActor}}, map[string]settings.Change{
		"servers.description_editable": {Value: false},
	}); err != nil {
		t.Fatal(err)
	}
	if res := patch(map[string]any{"description": "Anders"}); res.Status != http.StatusForbidden || res.Code() != "forbidden" {
		t.Fatalf("locked description: %d %s", res.Status, res.Body)
	}
	if res := patch(map[string]any{"name": "renamed", "description": "Mein Server"}); res.Status != http.StatusOK {
		t.Fatalf("rename with the unchanged description: %d %s", res.Status, res.Body)
	}
}
