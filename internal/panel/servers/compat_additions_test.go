package servers_test

import (
	"slices"
	"testing"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity/activitytest"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The image of a server changes with server.startup.image alone, to an image
// of the egg only, and nothing but the image changes. The native change keeps
// asking for server.startup.update.
//
// Task: TASK-0531 AC-01 (S-01)
func TestImageAlone(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	s := w.p.App.Servers
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": w.p.CreateEgg(w.root, startupEgg()).ID, "skip_install": true,
		"variables": []map[string]any{{"env_name": "MOTD", "value": "mine"}, {"env_name": "SECRET_TOKEN", "value": hiddenMarker}}})
	const alt = "ghcr.io/halvo/test-server:alt"
	imager, _ := w.user("imager")
	w.member(srv, imager, "server.startup.image")
	reader, _ := w.user("reader")
	w.member(srv, reader, "server.startup.read", "server.startup.update")
	stranger, _ := w.user("stranger")
	present := func() (image, rest string) {
		t.Helper()
		return str(w.text("SELECT image_label FROM servers.servers WHERE id = $1", srv)),
			str(w.text(`SELECT (to_jsonb(s) - 'image_label' - 'generation' - 'config_generation')::text ||
				(SELECT jsonb_agg(to_jsonb(v) ORDER BY v.env_name)::text FROM servers.server_variables v WHERE v.server_id = s.id) FROM servers.servers s WHERE s.id = $1`, srv))
	}
	image, rest := present()
	generation := w.gen(srv)

	for name, c := range map[string]struct {
		subject   authz.Subject
		reference string
		want      apierrors.Code
	}{
		"without the permission": {paneltest.Subject(reader), alt, apierrors.Forbidden},
		"a stranger":             {paneltest.Subject(stranger), alt, apierrors.NotFound},
		"an image of nobody":     {paneltest.Subject(imager), "ghcr.io/halvo/other:latest", apierrors.ValidationFailed},
		"a label":                {paneltest.Subject(imager), "Alt", apierrors.ValidationFailed},
		"no image":               {paneltest.Subject(imager), "", apierrors.ValidationFailed},
	} {
		if err := s.UpdateClientImage(t.Context(), c.subject, srv, c.reference); problem.CodeOf(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	label := "Alt"
	if _, err := s.UpdateClientStartup(t.Context(), paneltest.Subject(imager), srv, servers.ClientStartupInput{ImageLabel: &label}); problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("the native change with the image permission alone: %v", err)
	}
	w.exec("UPDATE servers.servers SET restore_state = 'running' WHERE id = $1", srv)
	if err := s.UpdateClientImage(t.Context(), paneltest.Subject(imager), srv, alt); problem.CodeOf(err) != apierrors.ServerRestoring {
		t.Errorf("during a restore: %v", err)
	}
	w.exec("UPDATE servers.servers SET restore_state = NULL WHERE id = $1", srv)
	if i, r := present(); i != image || r != rest || w.gen(srv) != generation {
		t.Fatalf("a refused change wrote %s, generation %d", i, w.gen(srv))
	}

	if err := s.UpdateClientImage(t.Context(), paneltest.Subject(imager), srv, alt); err != nil {
		t.Fatal(err)
	}
	if i, r := present(); i != "Alt" || r != rest || w.gen(srv) != generation+1 {
		t.Fatalf("image %s, generation %d\n%s\n%s", i, w.gen(srv), r, rest)
	}
	activitytest.AssertOne(t, w.p.Pool, genactivity.ServerStartupImage, activitytest.Server(srv), activitytest.Actor(genactivity.UserActor, imager.ID),
		activitytest.Props(map[string]any{"image": "Alt"}))

	w.exec("UPDATE servers.servers SET custom_image = 'ghcr.io/halvo/custom:1' WHERE id = $1", srv)
	if err := s.UpdateClientImage(t.Context(), paneltest.Subject(imager), srv, startupEgg().Images[0].Ref); problem.CodeOf(err) != apierrors.ValidationFailed {
		t.Errorf("over the custom image of an administrator: %v", err)
	}
}

// A change of the image takes a place in the rate of the startup changes.
//
// Task: TASK-0531 AC-01 (S-09)
func TestImageAloneIsRateLimited(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(nil)
	for range servers.ClientStartupRate {
		if err := w.p.App.Servers.UpdateClientImage(t.Context(), paneltest.Subject(w.owner), srv, "nothing"); problem.CodeOf(err) != apierrors.ValidationFailed {
			t.Fatal(err)
		}
	}
	if err := w.p.App.Servers.UpdateClientImage(t.Context(), paneltest.Subject(w.owner), srv, "nothing"); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("one more: %v", err)
	}
	if err := w.p.App.Servers.AdmitClientStartup(t.Context(), paneltest.Subject(w.owner), srv, false); problem.CodeOf(err) != apierrors.RateLimited {
		t.Fatalf("the native change: %v", err)
	}
}

// The images of the egg need server.startup.read.
//
// Task: TASK-0531 AC-01 (S-01)
func TestClientImages(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	srv := w.ownedServer(map[string]any{"egg": "egg_id", "egg_id": w.p.CreateEgg(w.root, startupEgg()).ID, "skip_install": true})
	got, err := w.p.App.Servers.ClientImages(t.Context(), paneltest.Subject(w.owner), srv)
	if err != nil || !slices.EqualFunc(got, startupEgg().Images, func(a, b format.Image) bool { return a.Label == b.Label && a.Ref == b.Ref }) {
		t.Fatalf("%+v, %v", got, err)
	}
	if got, err := w.p.App.Servers.ClientImages(t.Context(), paneltest.Subject(w.owner), w.ownedServer(nil)); err != nil || len(got) == 0 {
		t.Fatalf("the test server: %+v, %v", got, err)
	}
	mate, _ := w.user("mate")
	w.member(srv, mate, "server.startup.update", "server.startup.image")
	if _, err := w.p.App.Servers.ClientImages(t.Context(), paneltest.Subject(mate), srv); problem.CodeOf(err) != apierrors.Forbidden {
		t.Fatalf("without server.startup.read: %v", err)
	}
}

// ChangeSubuser computes the new set from the permissions on the locked row:
// of two changes at the same time, none is lost. The rule about permissions
// that the actor does not hold stays.
//
// Task: TASK-0531 AC-03 (S-01, S-03)
func TestChangeSubuserKeepsAConcurrentChange(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	s, srv := w.p.App.Servers, w.ownedServer(nil)
	mate, _ := w.user("mate")
	id := w.member(srv, mate, "server.console.read")
	with := func(add permissions.Permission) func([]permissions.Permission) []string {
		return func(present []permissions.Permission) []string {
			out := []string{string(add)}
			for _, p := range present {
				out = append(out, string(p))
			}
			return out
		}
	}
	before, _ := w.grantGeneration(srv)
	second := make(chan error, 1)
	_, err := s.ChangeSubuser(t.Context(), paneltest.Subject(w.owner), srv, id, func(present []permissions.Permission) []string {
		go func() {
			_, err := s.ChangeSubuser(t.Context(), paneltest.Subject(w.owner), srv, id, with(permissions.ServerFilesRead))
			second <- err
		}()
		w.p.WaitReadyOrBlocked(t, nil)
		return with(permissions.ServerPowerStart)(present)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSubuser(t.Context(), paneltest.Subject(w.owner), srv, id)
	slices.Sort(got.Permissions)
	if want := []permissions.Permission{permissions.ServerConsoleRead, permissions.ServerFilesRead, permissions.ServerPowerStart}; err != nil || !slices.Equal(got.Permissions, want) {
		t.Fatalf("%v, %v", got.Permissions, err)
	}
	if after, _ := w.grantGeneration(srv); after != before+2 {
		t.Fatalf("grant generation %d after %d", after, before)
	}

	deputy, _ := w.user("deputy")
	deputyID := w.member(srv, deputy, "server.subusers.update")
	onlyReads, _ := w.user("reads")
	w.member(srv, onlyReads, "server.subusers.read")
	none := func([]permissions.Permission) []string { t.Error("asked for the set"); return nil }
	for name, c := range map[string]struct {
		subject authz.Subject
		id      string
		next    func([]permissions.Permission) []string
		want    apierrors.Code
	}{
		"gives what the actor does not hold":  {paneltest.Subject(deputy), id, with(permissions.ServerFilesDelete), apierrors.Forbidden},
		"takes what the actor does not hold":  {paneltest.Subject(deputy), id, func([]permissions.Permission) []string { return nil }, apierrors.Forbidden},
		"without server.subusers.update":      {paneltest.Subject(onlyReads), id, none, apierrors.Forbidden},
		"a membership that this server lacks": {paneltest.Subject(w.owner), "sub_00000000000000000000000000", none, apierrors.NotFound},
	} {
		if _, err := s.ChangeSubuser(t.Context(), c.subject, srv, c.id, c.next); problem.CodeOf(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}

	// The deputy loses the permission while their change waits for the server:
	// they do not learn the present set.
	if _, err := s.ChangeSubuser(t.Context(), paneltest.Subject(w.owner), srv, deputyID, func([]permissions.Permission) []string {
		go func() {
			_, err := s.ChangeSubuser(t.Context(), paneltest.Subject(deputy), srv, id, none)
			second <- err
		}()
		w.p.WaitReadyOrBlocked(t, nil)
		return []string{"server.console.read"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; problem.CodeOf(err) != apierrors.Forbidden {
		t.Errorf("after the permission was taken: %v", err)
	}
}
