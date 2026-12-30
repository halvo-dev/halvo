package eggs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/halvo/halvo/internal/panel/eggs/defaults"
	eggsjobs "github.com/halvo/halvo/internal/panel/eggs/jobs"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// seedEgg is a bundled egg without a UUID, as Pterodactyl exports it. marker
// tells two versions of the file apart.
func seedEgg(key, name, marker string) defaults.Bundled {
	return defaults.Bundled{Key: key, Source: []byte(`{"meta":{"version":"PTDL_v2","update_url":null},"exported_at":"2026-01-01T00:00:00+00:00",
	"name":"` + name + `","author":"a@example.test","description":"` + marker + `","features":null,
	"docker_images":{"Debian":"ghcr.io/pterodactyl/yolks:debian"},"file_denylist":[],"startup":"./server",
	"config":{"files":"{}","startup":"{\"done\":\"Done\"}","logs":"{}","stop":"^C"},
	"scripts":{"installation":{"script":"echo hi","container":"ghcr.io/pterodactyl/installers:alpine","entrypoint":"ash"}},"variables":[]}`)}
}

func (e *env) seed(list ...defaults.Bundled) error {
	return e.p.App.Eggs.SeedBundled(context.Background(), list)
}

func (e *env) mustSeed(list ...defaults.Bundled) {
	e.t.Helper()
	if err := e.seed(list...); err != nil {
		e.t.Fatal(err)
	}
}

// state is every egg as "name vN description", and the settled keys.
func (e *env) state() string {
	e.t.Helper()
	return seedState(e.t, e.p)
}

func seedState(t testing.TB, p *paneltest.Panel) string {
	t.Helper()
	var eggs, keys []string
	if err := p.Pool.QueryRow(context.Background(), `SELECT
		(SELECT coalesce(array_agg(concat_ws(' ', definition->>'name', 'v' || version, definition->>'description') ORDER BY id), '{}') FROM eggs.eggs),
		(SELECT coalesce(array_agg(key ORDER BY key), '{}') FROM eggs.bundled_eggs)`).Scan(&eggs, &keys); err != nil {
		t.Fatal(err)
	}
	return strings.Join(eggs, ", ") + " | " + strings.Join(keys, " ")
}

func (e *env) wantState(when, want string) {
	e.t.Helper()
	if got := e.state(); got != want {
		e.t.Errorf("%s: %s\nwant %s", when, got, want)
	}
}

// idOf is the ID of the only egg with this name.
func (e *env) idOf(name string) (id string) {
	e.t.Helper()
	if err := e.p.Pool.QueryRow(context.Background(), `SELECT id FROM eggs.eggs WHERE definition->>'name' = $1`, name).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// A fresh install gets every bundled egg when the panel starts, before there is
// an admin. They are normal imported eggs, and the activity log names the
// system.
//
// Task: TASK-0573 AC-01
func TestSeedOnAFreshInstall(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{Workers: 1})
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	count := func(sql string) (n int) {
		t.Helper()
		if err := p.Pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	paneltest.Eventually(t, 30*time.Second, "every bundled egg is settled", func() bool {
		return count("SELECT count(*) FROM eggs.bundled_eggs") == len(list)
	})
	if n := count("SELECT count(*) FROM eggs.eggs WHERE source_format IS NOT NULL AND source_definition_sha256 IS NOT NULL AND source_update_url IS NULL"); n != len(list) {
		t.Errorf("%d imported eggs, want %d", n, len(list))
	}
	if n := count("SELECT count(*) FROM activity.events WHERE event = 'admin:egg.create' AND actor_kind = 'system'"); n != len(list) {
		t.Errorf("%d events of the system, want %d", n, len(list))
	}
	var page struct {
		Data []struct {
			ID, Name string
		} `json:"data"`
	}
	admin := p.Login(p.CreateUser("root", true))
	p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs?limit=100", Cookie: admin}).JSON(t, &page)
	if len(page.Data) != len(list) || page.Data[0].Name != "Bungeecord" || page.Data[3].Name != "Rust" {
		t.Fatalf("the list shows %+v", page.Data)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/application/eggs/" + page.Data[3].ID, Cookie: admin}); res.Status != http.StatusOK || !strings.Contains(string(res.Body), `"EGG_HOSTNAME"`) {
		t.Errorf("the Rust egg: %d %s", res.Status, res.Body)
	}

	// The next start changes nothing.
	before := seedState(t, p)
	w := &eggsjobs.SeedWorker{Service: p.App.Eggs}
	if err := w.Work(context.Background(), &river.Job[eggsjobs.SeedArgs]{}); err != nil {
		t.Fatal(err)
	}
	if after := seedState(t, p); after != before {
		t.Errorf("a second run changed the eggs:\n%s\n%s", before, after)
	}
}

// An update of the panel brings only eggs that are new in it. What an admin
// edited stays, what an admin deleted does not come back, and a newer file of
// an egg reaches only an install that never had it.
//
// Task: TASK-0573 AC-01
func TestSeedLeavesTheEggsOfTheAdmin(t *testing.T) {
	e := newEnv(t)
	e.mustSeed(seedEgg("kept", "Kept", "old"), seedEgg("edited", "Edited", "old"), seedEgg("deleted", "Deleted", "old"))
	e.wantState("first start", "Kept v1 old, Edited v1 old, Deleted v1 old | deleted edited kept")

	id := e.idOf("Edited")
	egg, err := e.p.App.Eggs.Load(context.Background(), e.p.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	def := egg.Definition.Clone()
	def.Name, def.Description = "Renamed", "by hand"
	e.edit(id, 1, def)
	if res := e.do(http.MethodDelete, "/api/application/eggs/"+e.idOf("Deleted"), nil); res.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", res.Status, res.Body)
	}

	e.mustSeed(seedEgg("kept", "Kept", "new"), seedEgg("edited", "Edited", "new"), seedEgg("deleted", "Deleted", "new"), seedEgg("added", "Added", "new"))
	e.wantState("after an update", "Kept v1 old, Renamed v2 by hand, Added v1 new | added deleted edited kept")

	fresh := newEnv(t)
	fresh.mustSeed(seedEgg("kept", "Kept", "new"))
	fresh.wantState("a fresh install", "Kept v1 new | kept")
}

// An egg that the admin imported before is not imported again: not one with the
// same name, the same file or the same UUID. It counts as done, so it does not
// come either when the admin deletes theirs.
//
// Task: TASK-0573 AC-01
func TestSeedLeavesOutWhatIsThere(t *testing.T) {
	e := newEnv(t)
	byName, byFile := seedEgg("name", "Same name", "bundled"), seedEgg("file", "Same file", "bundled")
	byUUID := defaults.Bundled{Key: "uuid", Source: []byte(sourceEgg("Bundled", "bundled"))}
	byExport := defaults.Bundled{Key: "export", Source: []byte(strings.Replace(sourceEgg("Exported", "bundled"), plcnUUID, "6da37ef6-58da-4169-90a6-e683e1721247", 1))}

	imported := func(source, rename string) string {
		t.Helper()
		p := e.previewOf(e.importContent(source))
		def := e.definition(p.Definition)
		def.Name, def.Description = rename, "mine"
		if res := e.confirm(p.ID, map[string]any{"target_egg_id": nil, "expected_version": nil, "definition": def}); res.Status != http.StatusCreated {
			t.Fatalf("import: %d %s", res.Status, res.Body)
		}
		return e.idOf(rename)
	}
	own := paneltest.EggDefinition()
	own.Name, own.Description = "Same name", "mine"
	mine := []string{e.p.CreateEgg(e.root, own).ID, imported(string(byFile.Source), "File"), imported(sourceEgg("Bundled", "older"), "UUID")}
	own.Name = "Export"
	exported := e.p.CreateEgg(e.root, own).ID
	if _, err := e.p.Pool.Exec(context.Background(), "UPDATE eggs.eggs SET export_uuid = '6da37ef6-58da-4169-90a6-e683e1721247' WHERE id = $1", exported); err != nil {
		t.Fatal(err)
	}
	mine = append(mine, exported)

	e.mustSeed(byName, byFile, byUUID, byExport)
	e.wantState("with the eggs of the admin", "Same name v1 mine, File v1 mine, UUID v1 mine, Export v1 mine | export file name uuid")
	for _, id := range mine {
		if res := e.do(http.MethodDelete, "/api/application/eggs/"+id, nil); res.Status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
	}
	e.mustSeed(byName, byFile, byUUID, byExport)
	e.wantState("without them", " | export file name uuid")
}

// One egg that fails does not hold up the others. It leaves nothing behind, so
// the next run brings it.
//
// Task: TASK-0573 AC-01
func TestSeedFailure(t *testing.T) {
	e := newEnv(t)
	invalid := seedEgg("invalid", "Invalid", "x")
	invalid.Source = []byte(strings.Replace(string(invalid.Source), `"ghcr.io/pterodactyl/yolks:debian"`, `"not an image"`, 1))
	unreadable := defaults.Bundled{Key: "unreadable", Source: []byte("{")}
	stop := errors.New("the database stopped")
	e.p.App.Eggs.SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		var broken bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM eggs.eggs WHERE definition->>'name' = 'Broken')").Scan(&broken); err != nil || !broken {
			return err
		}
		return stop
	})
	err := e.seed(invalid, unreadable, seedEgg("broken", "Broken", "x"), seedEgg("good", "Good", "x"))
	if err == nil || !errors.Is(err, stop) {
		t.Fatalf("error %v", err)
	}
	for _, key := range []string{"invalid", "unreadable", "broken"} {
		if !strings.Contains(err.Error(), "bundled egg "+key+":") {
			t.Errorf("the error does not name %s: %v", key, err)
		}
	}
	e.wantState("with three that fail", "Good v1 x | good")

	e.p.App.Eggs.SetBeforeCommit(nil)
	e.mustSeed(seedEgg("invalid", "Invalid", "fixed"), seedEgg("broken", "Broken", "x"), seedEgg("good", "Good", "x"))
	e.wantState("the next run", "Good v1 x, Invalid v1 fixed, Broken v1 x | broken good invalid")
}

// Two panel processes that start at the same time import an egg once.
//
// Task: TASK-0573 AC-01
func TestSeedTwiceAtOnce(t *testing.T) {
	e := newEnv(t)
	locked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.p.App.Eggs.SetBeforeCommit(func(context.Context, pgx.Tx) error {
		once.Do(func() { close(locked); <-release })
		return nil
	})
	first, second, ready := make(chan error, 1), make(chan error, 1), make(chan struct{})
	go func() { first <- e.seed(seedEgg("one", "One", "x")) }()
	paneltest.Wait(t, locked)
	// The second one names the egg differently, so only the key can stop it.
	go func() { second <- e.seed(seedEgg("one", "Another", "y")); close(ready) }()
	e.p.WaitReadyOrBlocked(t, ready)
	close(release)
	if err := errors.Join(<-first, <-second); err != nil {
		t.Fatal(err)
	}
	e.wantState("after both", "One v1 x | one")
}

// The job runs at every start of the panel and again soon after a failure.
//
// Task: TASK-0573 AC-01
func TestSeedJobIsScheduled(t *testing.T) {
	workers := river.NewWorkers()
	eggsjobs.Register(workers, nil)
	if err := river.AddWorkerSafely(workers, &eggsjobs.SeedWorker{}); err == nil {
		t.Error("the import of the bundled eggs has no worker")
	}
	if n := len(eggsjobs.Periodic()); n != 3 {
		t.Errorf("%d periodic jobs, want 3", n)
	}
	list, err := defaults.Upstream()
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, b := range list {
		keys = append(keys, b.Key)
	}
	slices.Sort(keys)
	if len(slices.Compact(keys)) != len(list) {
		t.Error(fmt.Sprint("a key names two eggs: ", keys))
	}
}
