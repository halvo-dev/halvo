package nodesettings_test

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestHelloAndGetServerCarryCompleteNodeSettings(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := p.CreateUser("snapshotadmin", true)
	cookie := p.Login(admin)
	d := p.EnrollNode("snapshot")
	d.MustHello(t)
	server, _ := p.CreateServer(cookie, d.NodeID, admin.ID)
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	h, err := p.App.Databases.SaveHost(t.Context(), paneltest.Subject(admin), "", databases.HostInput{Name: "Snapshots", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{d.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: d.NodeID, Address: "10.0.0.20", Port: 3306}}})
	if err != nil {
		t.Fatal(err)
	}
	expected, err := p.App.NodeSettings.WireSnapshot(t.Context(), d.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if len(expected.GetContainerAccess()) != 1 || len(expected.GetProtectedTuples()) == 0 {
		t.Fatal("incomplete source settings")
	}
	hello := d.MustHello(t)
	get, err := d.Client().GetServer(t.Context(), &daemonv1.GetServerRequest{ServerId: server})
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(expected, hello.GetNodeSettings()) || !proto.Equal(expected, get.GetNodeSettings()) {
		t.Fatal("Hello/GetServer omitted or replaced complete settings")
	}
	// A host deletion is a revisioned revocation even while no stream exists.
	if err := p.App.Databases.DeleteHost(t.Context(), paneltest.Subject(admin), h.ID); err != nil {
		t.Fatal(err)
	}
	latest := d.MustHello(t).GetNodeSettings()
	if len(latest.GetContainerAccess()) != 0 || len(latest.GetProtectedTuples()) == 0 {
		t.Fatal("offline node did not receive the revocation at Hello")
	}
	if expected.GetSettingsRevision() == 0 || latest.GetSettingsRevision() <= expected.GetSettingsRevision() || len(expected.GetContainerAccess()) != 1 {
		t.Fatal("stale grant snapshot was relabelled or latest revocation lacks a newer revision")
	}
}

func TestConnectedNodeReceivesRevisionedRevocationAndRetriesUntilReadBack(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("connected-settings-admin", true))
	d := p.EnrollNode("connected-settings")
	d.MustHello(t)
	registry, ok := p.App.Registry.(*nodelink.MemRegistry)
	if !ok {
		t.Fatal("unexpected registry")
	}
	connection := registry.Attach(d.NodeID, 1)
	defer registry.Detach(connection)
	p.App.Databases.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
		return databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}, nil
	}
	in := databases.HostInput{Name: "Connected database", Host: "10.0.0.20", Port: 3306, AdminUser: "root", Password: secret.New("fixture-password"), TLSMode: "required", AllowPrivate: true, NodeIDs: []string{d.NodeID}, ContainerAccess: []openapi.DatabaseContainerAccess{{NodeId: d.NodeID, Address: "10.0.0.20", Port: 3306}}}
	host, err := p.App.Databases.SaveHost(t.Context(), admin, "", in)
	if err != nil {
		t.Fatal(err)
	}
	next := func() *daemonv1.Command {
		t.Helper()
		select {
		case command := <-connection.Out():
			return command
		default:
			t.Fatal("no settings push to connected node")
			return nil
		}
	}
	grant := next()
	if grant.GetApplyNodeSettings() == nil || len(grant.GetApplyNodeSettings().GetNodeSettings().GetContainerAccess()) != 1 {
		t.Fatal("grant command omitted complete snapshot")
	}
	at := p.Clock.Now()
	in.Password = secret.Secret{}
	in.ContainerAccess = nil
	if _, err := p.App.Databases.SaveHost(t.Context(), admin, host.ID, in); err != nil {
		t.Fatal(err)
	}
	revoke := next()
	snapshot := revoke.GetApplyNodeSettings().GetNodeSettings()
	if p.Clock.Now().Sub(at) > 60*time.Second || len(snapshot.GetContainerAccess()) != 0 || snapshot.GetSettingsRevision() <= grant.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision() {
		t.Fatal("revocation not enforced by a newer immediate push")
	}
	apply := func(command *daemonv1.Command, revision uint64, includeOutcome bool) {
		result := paneltest.ResultMsg(command.GetCommandId(), "")
		if includeOutcome {
			result.NodeSettings = &daemonv1.NodeSettingsOutcome{SettingsRevision: revision}
		}
		if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, 1, &daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}); err != nil {
			t.Fatal(err)
		}
	}
	apply(grant, grant.GetApplyNodeSettings().GetNodeSettings().GetSettingsRevision(), true)
	if _, err := p.App.NodeLink.Process(t.Context(), d.NodeID, 1, paneltest.Accepted(revoke.GetCommandId(), p.Clock.Now().Add(nodesettings.CommandLifetime))); err != nil {
		t.Fatal(err)
	}
	apply(revoke, 0, false)
	apply(revoke, snapshot.GetSettingsRevision()-1, true)
	if acknowledged(t, p, d.NodeID) {
		t.Fatal("stale/missing nft read-back acknowledged current settings")
	}
	for i := 0; i < 3; i++ {
		p.Clock.Advance(nodesettings.RetryInterval)
		if err := p.App.NodeSettings.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		retry := next()
		if retry.GetCommandId() != revoke.GetCommandId() || !proto.Equal(snapshot, retry.GetApplyNodeSettings().GetNodeSettings()) {
			t.Fatal("retry changed command identity or snapshot")
		}
	}
	apply(revoke, snapshot.GetSettingsRevision(), true)
	if !acknowledged(t, p, d.NodeID) {
		t.Fatal("applied revision did not acknowledge settings")
	}
	p.Clock.Advance(nodesettings.RetryInterval)
	if err := p.App.NodeSettings.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connection.Out():
		t.Fatal("push continued after valid acknowledgement")
	default:
	}
}
