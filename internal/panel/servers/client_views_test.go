package servers_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// allPages reads ListEveryState to its end.
func (w *lw) allPages(subj authz.Subject, limit int) []string {
	w.t.Helper()
	got := []string{}
	for after := ""; ; {
		list, next, err := w.p.App.Servers.ListEveryState(context.Background(), subj, after, limit)
		if err != nil {
			w.t.Fatal(err)
		}
		if len(list) > limit {
			w.t.Fatalf("%d servers on a page of %d", len(list), limit)
		}
		for _, srv := range list {
			got = append(got, srv.ID)
		}
		if next == "" {
			return got
		}
		if next <= after {
			w.t.Fatalf("the page after %s ends at %s", after, next)
		}
		after = next
	}
}

// TASK-0530: the list over all servers gives nobody a server that they may
// not read. A root admin and their key read all of them but a deleted one;
// the key only with server.details.read. GetMany and ClientStartups leave out
// the servers of others in the same way.
func TestListEveryStateIsCheckedPerServer(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	member, _ := w.user("member")
	stranger, _ := w.user("stranger")
	owned, other, admins := w.ownedServer(nil), w.ownedServer(nil), w.mustCreateWith(nil, nil)
	gone := w.ownedServer(nil)
	w.member(other, member, "server.console.read")
	w.exec(`UPDATE servers.servers SET deletion_state = 'pending' WHERE id = $1`, gone)
	all := []string{owned, other, admins}
	slices.Sort(all)

	key := func(user, scope string, root bool) authz.Subject {
		var scopes []string
		if scope != "" {
			scopes = []string{scope}
		}
		return authz.NewKeySubject(user, ids.New(ids.Key), authz.AccountKey, scopes, root)
	}
	for _, c := range []struct {
		name string
		subj authz.Subject
		want []string
	}{
		{"root", authz.Subject{UserID: w.root.ID, RootAdmin: true}, all},
		{"key of root", key(w.root.ID, "", true), all},
		{"key of root for the details", key(w.root.ID, "server.details.read", true), all},
		{"key of a former root", key(w.root.ID, "", false), []string{admins}},
		{"owner", authz.Subject{UserID: w.owner.ID}, slices.DeleteFunc(slices.Clone(all), func(id string) bool { return id == admins })},
		{"member", authz.Subject{UserID: member.ID}, []string{other}},
		{"key of the member", key(member.ID, "", false), []string{other}},
		{"stranger", authz.Subject{UserID: stranger.ID}, []string{}},
		{"nobody", authz.Subject{}, []string{}},
	} {
		for _, limit := range []int{1, 2, 100} {
			if got := w.allPages(c.subj, limit); !slices.Equal(got, c.want) {
				t.Errorf("%s, pages of %d: %v, want %v", c.name, limit, got, c.want)
			}
		}
		many, err := w.p.App.Servers.GetMany(context.Background(), c.subj, append(slices.Clone(all), gone))
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, srv := range many {
			got = append(got, srv.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: GetMany has %v, want %v", c.name, got, c.want)
		}
	}

	// The startup of servers that somebody else read.
	list, err := w.p.App.Servers.GetMany(context.Background(), authz.Subject{UserID: w.root.ID, RootAdmin: true}, all)
	if err != nil {
		t.Fatal(err)
	}
	startups, err := w.p.App.Servers.ClientStartups(context.Background(), authz.Subject{UserID: member.ID}, list)
	if err != nil || len(startups) != 1 || startups[other].EggID == "" {
		t.Errorf("the member sees the startups %v (%v), want the one of %s", startups, err, other)
	}
}

// TASK-0530: GetMany is Get for each server, in the order asked for, without
// duplicates and without what is no server.
func TestGetManyIsGet(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	member, _ := w.user("member")
	first, second := w.ownedServer(nil), w.ownedServer(map[string]any{"name": "second"})
	w.member(first, member, "server.console.read")
	w.member(second, member)
	w.exec(`UPDATE servers.servers SET backup_limit = 7 WHERE id = $1`, second)
	subj, ctx := authz.Subject{UserID: member.ID}, context.Background()
	got, err := w.p.App.Servers.GetMany(ctx, subj, []string{second, first, second, ids.New(ids.Server), "x", ""})
	if err != nil || len(got) != 2 {
		t.Fatalf("%d servers, %v", len(got), err)
	}
	for i, id := range []string{second, first} {
		want, err := w.p.App.Servers.Get(ctx, subj, id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("GetMany has\n%+v\nGet has\n%+v", got[i], want)
		}
	}
	if none, err := w.p.App.Servers.GetMany(ctx, subj, nil); err != nil || len(none) != 0 {
		t.Errorf("no IDs: %v, %v", none, err)
	}
}

const shown = "[hidden]"

// TASK-0530: the start command that a client sees. The value of a hidden
// variable is in nobody's, without server.startup.read no value is, and a
// placeholder in a value stays text (S-05).
func TestClientStartups(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	w.mustAllocs("192.0.2.10", "25570")
	member, _ := w.user("member")
	def := startupEgg()
	def.Features = []string{"eula"}
	def.Startup[0].Argv = append(def.Startup[0].Argv, "--token={{var.SECRET_TOKEN}}", "--on", "{{server.primary_ip}}:{{server.primary_port}}")
	egg := w.p.CreateEgg(w.root, def).ID
	values := []map[string]any{
		{"env_name": "SECRET_TOKEN", "value": hiddenMarker}, {"env_name": "MOTD", "value": "{{var.SECRET_TOKEN}} hi"}}
	srv := w.mustCreateWith(explicit(w.alloc("192.0.2.10", 25570)), map[string]any{"owner_id": w.owner.ID, "egg": "egg_id", "egg_id": egg, "variables": values})
	w.member(srv, member, "server.console.read")
	ctx := context.Background()
	startup := func(subj authz.Subject) servers.ClientStartup {
		t.Helper()
		list, err := w.p.App.Servers.GetMany(ctx, subj, []string{srv})
		if err != nil || len(list) != 1 {
			t.Fatalf("%d servers, %v", len(list), err)
		}
		got, err := w.p.App.Servers.ClientStartups(ctx, subj, list)
		if err != nil {
			t.Fatal(err)
		}
		return got[srv]
	}
	line := func(greeting, motd string) string {
		return "/halvo-test-server --port 25565 --greeting " + greeting + " --motd " + motd + " --token=" + shown + " --on 192.0.2.10:25570"
	}
	full, masked := line("Halvo test server", "{{var.SECRET_TOKEN}} hi"), line(shown, shown)
	owner := authz.Subject{UserID: w.owner.ID}
	noStartup := authz.NewKeySubject(w.owner.ID, ids.New(ids.Key), authz.AccountKey, []string{string(permissions.ServerDetailsRead)}, false)

	got := startup(owner)
	if got.Invocation != full || got.EggID != egg || got.EggName != "Startup egg" || !slices.Equal(got.Features, def.Features) || got.Image != def.Images[0].Ref {
		t.Errorf("the owner sees %+v, want %s", got, full)
	}
	var names []string
	for _, v := range got.Variables {
		names = append(names, v.EnvName)
	}
	if !slices.Equal(names, []string{"HALVO_TEST_GREETING", "MOTD", "PLAYERS"}) {
		t.Errorf("the owner sees the variables %v", names)
	}
	if v := got.Variables[1]; v.Default != "hello" || v.Value != "{{var.SECRET_TOKEN}} hi" || v.UserAccess != "write" {
		t.Errorf("the variable is %+v", v)
	}
	if got := startup(authz.Subject{UserID: w.root.ID, RootAdmin: true}); got.Invocation != full {
		t.Errorf("the admin sees %q, want %q", got.Invocation, full)
	}
	for name, subj := range map[string]authz.Subject{"member": {UserID: member.ID}, "key without server.startup.read": noStartup} {
		if got := startup(subj); got.Invocation != masked || got.Variables != nil || got.Image != def.Images[0].Ref {
			t.Errorf("%s sees %+v, want %q", name, got, masked)
		}
	}
	w.exec(`UPDATE servers.servers SET custom_image = 'registry.example.com/own:1' WHERE id = $1`, srv)
	if got := startup(owner).Image; got != "registry.example.com/own:1" {
		t.Errorf("the image is %s", got)
	}
	w.exec(`UPDATE servers.servers SET suspended_at = now() WHERE id = $1`, srv)
	if got := startup(owner); got.Invocation != masked || got.Variables != nil {
		t.Errorf("the owner of a suspended server sees %+v", got)
	}
}

// The flags of the JVM planner take the place of the splice, a shell line is
// one text with its values, and the server's own line is the one in force.
func TestClientStartupsOfOtherEggs(t *testing.T) {
	w := newLifecycleWorld(t) // shell mode needs NodeLink v1.13
	shell := shellEgg()
	shell.Startup[0].Argv = []string{`exec ./srv --port {{server.container_port}} "{{var.HALVO_TEST_GREETING}}"`}
	java := format.TestServer()
	java.Name, java.Runtime, java.Images[0].JavaMajor = "JVM egg", ptr(format.RuntimeJVM), ptr[int64](21)
	java.Startup[0].Argv = []string{"/halvo-test-server", format.SpliceJVMOpts, "-jar", "server.jar"}
	ownLine := `./own "{{var.HALVO_TEST_GREETING}}"`
	create := func(def format.Definition, extra map[string]any) string {
		return w.ownedServer(with(map[string]any{"egg": "egg_id", "egg_id": w.p.CreateEgg(w.root, def).ID, "skip_install": true}, extra))
	}
	shellID, javaID := create(shell, nil), create(java, map[string]any{"limits": limits(2048, 100, 4096)})
	shell.Name = "Shell egg 2"
	ownID := create(shell, map[string]any{"startup_command": ownLine})
	subj, ctx := authz.Subject{UserID: w.owner.ID}, context.Background()
	startups := func() map[string]servers.ClientStartup {
		t.Helper()
		list, err := w.p.App.Servers.GetMany(ctx, subj, []string{shellID, javaID, ownID})
		if err != nil {
			t.Fatal(err)
		}
		got, err := w.p.App.Servers.ClientStartups(ctx, subj, list)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := startups()
	if want := `exec ./srv --port 25565 "Halvo test server"`; got[shellID].Invocation != want {
		t.Errorf("shell line %q, want %q", got[shellID].Invocation, want)
	}
	if want := `./own "Halvo test server"`; got[ownID].Invocation != want {
		t.Errorf("own line %q, want %q", got[ownID].Invocation, want)
	}
	line := got[javaID].Invocation
	if !strings.HasPrefix(line, "/halvo-test-server -X") || !strings.HasSuffix(line, " -jar server.jar") || !strings.Contains(line, " -Xmx") || strings.Contains(line, "{{") {
		t.Errorf("JVM line %q", line)
	}

	// A short line can stand for half a megabyte of values.
	own := func(line string) string {
		t.Helper()
		w.exec(`UPDATE servers.servers SET startup_command = $2 WHERE id = $1`, ownID, line)
		return startups()[ownID].Invocation
	}
	const value = "{{var.HALVO_TEST_GREETING}}"
	w.exec(`INSERT INTO servers.server_variables (server_id, egg_id, env_name, value)
		SELECT id, egg_id, 'HALVO_TEST_GREETING', repeat('é', 2048) FROM servers.servers WHERE id = $1
		ON CONFLICT (server_id, env_name) DO UPDATE SET value = excluded.value`, ownID)
	if got := own("x" + strings.Repeat(value, 150)); len(got) > servers.MaxInvocationBytes || len(got) < servers.MaxInvocationBytes-4 || !strings.HasPrefix(got, "xéé") || !strings.HasSuffix(got, "éé…") || !utf8.ValidString(got) {
		t.Errorf("a line of %d bytes that ends with %q", len(got), got[max(0, len(got)-20):])
	}
	if got := own(strings.Repeat(value, servers.MaxInvocationBytes/4096)); got != strings.Repeat("é", servers.MaxInvocationBytes/2) {
		t.Errorf("a line that just fits has %d bytes and ends with %q", len(got), got[max(0, len(got)-20):])
	}
}

// ClientStartups costs the same number of queries for 1 and for 8 servers of
// the same egg and node.
func TestClientStartupsQueryCount(t *testing.T) {
	t.Parallel()
	w := newLW(t)
	var idList []string
	for range 8 {
		idList = append(idList, w.ownedServer(nil))
	}
	var queries atomic.Int64
	deps := w.p.App.Servers.Deps
	deps.Pool = w.p.TracedPool(func(string) { queries.Add(1) })
	svc, err := servers.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	subj, ctx := authz.Subject{UserID: w.owner.ID}, authz.WithGrantCache(context.Background())
	cost := func(n int) int64 {
		t.Helper()
		queries.Store(0)
		list, err := svc.GetMany(ctx, subj, idList[:n])
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.ClientStartups(ctx, subj, list)
		if err != nil || len(got) != n {
			t.Fatalf("%d startups, %v", len(got), err)
		}
		return queries.Load()
	}
	if one, eight := cost(1), cost(8); one != eight {
		t.Fatalf("8 servers cost %d queries, 1 server %d", eight, one)
	}
}
