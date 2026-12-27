package http_test

import (
	"net/http"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A change of the daemon settings is recorded once, with the names of the
// changed fields and never their values. A request that changes nothing or is
// refused records nothing.
//
// Task: TASK-0539 AC-03
func TestDaemonSettingsActivity(t *testing.T) {
	node, link := infra.SupportedContractVersions, nodelink.SupportedContractVersions
	infra.SupportedContractVersions = append([]string{infra.DaemonSettingsContractVersion}, node...)
	nodelink.SupportedContractVersions = infra.SupportedContractVersions
	t.Cleanup(func() { infra.SupportedContractVersions, nodelink.SupportedContractVersions = node, link })

	p := paneltest.New(t, paneltest.Options{})
	user := p.CreateUser("admin", true)
	admin := p.Login(user)
	d := p.EnrollNode("node")
	d.Contract = infra.DaemonSettingsContractVersion
	if _, err := d.Hello(nil, nil); err != nil {
		t.Fatal(err)
	}
	patch := func(want int, body map[string]any) {
		t.Helper()
		if res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/nodes/" + d.NodeID + "/daemon-settings", Cookie: admin, Body: body}); res.Status != want {
			t.Fatalf("%v: %d %s, want %d", body, res.Status, res.Body, want)
		}
	}
	patch(http.StatusOK, map[string]any{"log_level": "debug", "cpu_burst": false})
	patch(http.StatusOK, map[string]any{"log_level": "debug"})
	patch(http.StatusUnprocessableEntity, map[string]any{"log_level": "loud"})
	activitytest.AssertOne(t, p.Pool, genactivity.AdminNodeDaemonSettingsUpdate, activitytest.HasSubject("node", d.NodeID),
		activitytest.Actor(genactivity.UserActor, user.ID), activitytest.Prop("changed", []string{"log_level", "cpu_burst"}))
}
