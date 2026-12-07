package webhooks_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// subuser gives u a membership on the world's server with perms and
// returns its ID.
func (w *world) subuser(u paneltest.User, perms ...string) string {
	w.t.Helper()
	id := ids.New(ids.Subuser)
	w.exec(`INSERT INTO authz.subusers (id, server_id, user_id, permissions, created_at, updated_at) VALUES ($1, $2, $3, $4, now(), now())`,
		id, w.srv, u.ID, perms)
	return id
}

// serverHook creates a server webhook to a public host name; in tests its
// attempts fail at the dial (no network), which is enough to see whether a
// delivery was attempted.
func (w *world) serverHook(cookie string, events ...string) created {
	w.t.Helper()
	c, _ := w.create(cookie, w.serverPath(""), hook("https://hooks.example.com/x", events...), http.StatusCreated)
	return c
}

// AC-22, D46 (4): an owner change deactivates every server webhook of the
// server (reason owner_changed) and cancels its pending deliveries.
// AC: SPEC-0008 AC-22
func TestOwnerChangeDeactivates(t *testing.T) {
	w := newWorld(t)
	a := w.serverHook(w.ownerC, "server:backup.complete")
	b := w.serverHook(w.ownerC, "server:backup.complete")
	w.record(w.backupComplete())
	other := w.p.CreateUser("next-owner", false)
	newOwner := other.ID
	if _, err := w.p.App.Servers.UpdateDetails(context.Background(), paneltest.Subject(w.root), w.srv, servers.DetailsInput{OwnerID: &newOwner}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []created{a, b} {
		res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(c.ID), Cookie: w.rootC})
		var view created
		res.JSON(t, &view)
		if view.Active || view.Deactivated == nil || *view.Deactivated != "owner_changed" {
			t.Fatalf("%s", res.Body)
		}
		if ds := w.deliveries(c.ID); len(ds) != 1 || ds[0].State != "canceled" {
			t.Fatalf("%+v", ds)
		}
	}
}

// AC-22, D46 (4): when the creating subuser loses server.webhooks.manage,
// their webhooks are deactivated (permission_lost) before anything is sent.
// AC: SPEC-0008 AC-22
func TestPermissionLossDeactivates(t *testing.T) {
	w := newWorld(t)
	member := w.p.CreateUser("member", false)
	sub := w.subuser(member, "server.webhooks.manage", "server.webhooks.read")
	cookie := w.p.Login(member)
	c := w.serverHook(cookie, "server:backup.complete")
	ownerHook := w.serverHook(w.ownerC, "server:backup.complete")
	w.exec(`UPDATE authz.subusers SET permissions = '{server.webhooks.read}' WHERE id = $1`, sub)
	w.record(w.backupComplete())
	w.runDue()
	res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: w.serverPath(c.ID), Cookie: w.ownerC})
	var view created
	res.JSON(t, &view)
	if view.Active || view.Deactivated == nil || *view.Deactivated != "permission_lost" {
		t.Fatalf("%s", res.Body)
	}
	if ds := w.deliveries(c.ID); ds[0].State != "canceled" || ds[0].Attempts != 0 {
		t.Fatalf("%+v", ds[0])
	}
	// The owner's webhook is unaffected (its delivery was attempted).
	if ds := w.deliveries(ownerHook.ID); ds[0].Attempts != 1 {
		t.Fatalf("%+v", ds[0])
	}
	// The member can no longer manage webhooks at all.
	if res := w.p.Do(paneltest.Request{Method: http.MethodPatch, Path: w.serverPath(c.ID), Cookie: cookie, Body: map[string]any{"active": true}}); res.Status != http.StatusForbidden {
		t.Fatalf("%d", res.Status)
	}
}

// AC-22, D46 (4): during suspension deliveries are held, not sent, and
// expire after 24 h; after unsuspension held ones are sent.
// AC: SPEC-0008 AC-22
func TestSuspensionHolds(t *testing.T) {
	w := newWorld(t)
	c := w.serverHook(w.ownerC, "server:backup.complete")
	w.record(w.backupComplete())
	w.exec(`UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, w.srv)
	if n := w.runDue(); n != 0 {
		t.Fatal("sent while suspended")
	}
	if d := w.deliveries(c.ID)[0]; d.State != "pending" || d.Attempts != 0 {
		t.Fatalf("%+v", d)
	}
	w.p.Clock.Advance(2 * time.Minute)
	w.record(w.backupComplete())
	w.p.Clock.Advance(23*time.Hour + 59*time.Minute)
	w.runDue()
	ds := w.deliveries(c.ID)
	if ds[0].State != "canceled" || ds[0].ErrorType == nil || *ds[0].ErrorType != "urn:halvo:problem:server_suspended" || ds[1].State != "pending" {
		t.Fatalf("%+v", ds)
	}
	w.exec(`UPDATE servers.servers SET suspended_at = NULL WHERE id = $1`, w.srv)
	w.p.Clock.Advance(2 * time.Minute)
	w.runDue()
	if d := w.deliveries(c.ID)[1]; d.Attempts != 1 {
		t.Fatalf("not attempted after unsuspension: %+v", d)
	}
}

// AC-11, D21, D4: server webhooks receive no events hidden from the owner
// (an acting admin's, unless activity.show_admin_on_servers); global
// webhooks do. Server payloads project users to membership IDs or the owner
// marker, never usr_ IDs.
// AC: SPEC-0008 AC-11
func TestServerVisibilityAndProjection(t *testing.T) {
	w := newWorld(t)
	g := w.globalHook("server:subuser.create")
	s := w.serverHook(w.ownerC, "server:subuser.create")
	member := w.p.CreateUser("member", false)
	sub := w.subuser(member, "server.console.read")
	props, _ := genactivity.ServerSubuserCreateProperties{PermissionCount: 1}.Build()
	ev := genactivity.Event{Name: genactivity.ServerSubuserCreate, Actor: genactivity.Actor{Kind: genactivity.UserActor, ID: w.root.ID, IsAdmin: true},
		ServerID: w.srv, Subjects: []genactivity.Subject{{Type: "user", ID: member.ID}, {Type: "subuser", ID: sub}}, Properties: props}
	w.record(ev)
	if len(w.deliveries(s.ID)) != 0 || len(w.deliveries(g.ID)) != 1 {
		t.Fatal("admin event reached the server webhook")
	}
	w.setting("activity.show_admin_on_servers", true)
	w.record(ev)
	ev.Actor = genactivity.Actor{Kind: genactivity.UserActor, ID: w.owner.ID}
	w.record(ev)
	ds := w.deliveries(s.ID)
	if len(ds) != 2 {
		t.Fatalf("%d server deliveries", len(ds))
	}
	for _, d := range ds {
		if bytes.Contains(d.Payload, []byte("usr_")) || !bytes.Contains(d.Payload, []byte(`{"id":"`+sub+`","type":"user"}`)) {
			t.Fatalf("%s", d.Payload)
		}
	}
	if !bytes.Contains(ds[0].Payload, []byte(`"actor":{"id":null,"kind":"user"}`)) || !bytes.Contains(ds[1].Payload, []byte(`"actor":{"id":"owner","kind":"user"}`)) {
		t.Fatalf("%s\n%s", ds[0].Payload, ds[1].Payload)
	}
	if gd := w.deliveries(g.ID); !bytes.Contains(gd[0].Payload, []byte(w.root.ID)) || !bytes.Contains(gd[0].Payload, []byte(member.ID)) {
		t.Fatalf("global payload lost the global IDs: %s", gd[0].Payload)
	}
}

// AC-19 (webhook part): a stored fixture event goes through the Recorder and
// PostgreSQL into a global delivery whose body is byte-identical to the
// fixture's webhook_payload (with this panel's server, user and server
// name substituted).
// AC: SPEC-0008 AC-19
func TestFixturePayloadThroughPostgreSQL(t *testing.T) {
	w := newWorld(t)
	c := w.globalHook("server:sftp.write")
	w.exec(`UPDATE servers.servers SET name = 'Server' WHERE id = $1`, w.srv)
	checked := 0
	for _, f := range loadFixtures(t) {
		if !f.Valid || f.Name == "event-max-bounded" {
			continue // the bounded envelope fixture carries 32 foreign subjects
		}
		ev := storedEvent(t, f.StoredEvent)
		fixtureServer, fixtureUser := ev.ServerID, ev.Actor.ID
		ev.ServerID, ev.Actor.ID, ev.Subjects = w.srv, w.owner.ID, nil
		ev.ReportedByNode, ev.ReceivedAt = false, time.Time{}
		w.p.Clock.Set(ev.OccurredAt)
		ev.OccurredAt = time.Time{}
		w.record(ev)
		ds := w.deliveries(c.ID)
		got := ds[len(ds)-1].Payload
		want := strings.NewReplacer(fixtureServer, w.srv, fixtureUser, w.owner.ID).Replace(string(canonical(t, f.WebhookPayload)))
		if string(got) != want {
			t.Fatalf("%s:\n got %.400s\nwant %.400s", f.Name, got, want)
		}
		checked++
	}
	if checked < 3 {
		t.Fatalf("%d fixtures", checked)
	}
}
