package application_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/application"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/core/coretest"
	"github.com/halvo/halvo/internal/panel/eggs"
)

// greeting gives the recorded egg the variable that its startup command names.
func greeting(f *coretest.Fixture) {
	f.Request.Body = bytes.Replace(f.Request.Body, []byte(`"variables": []`), []byte(`"variables": [{"name":"Greeting","description":"","env_variable":"GREETING",
		"default_value":"hello","user_viewable":true,"user_editable":true,"rules":["required","string"],"sort":1}]`), 1)
}

// AC: SPEC-0016 AC-06 (A49 to A52)
func TestReplayEggWrites(t *testing.T) {
	w := newWorld(t, compat.Pelican).seed()
	w.replay("A51/in-use")
	// The recorded startup command names a variable that the egg does not have.
	refused(t, w.send("A50/import", w.root, nil), http.StatusUnprocessableEntity, "ValidationException", "startup_commands.Default")
	w.replayWith("A50/import", greeting, nil)
	if n := w.count(`SELECT count(*) FROM eggs.eggs`); n != 4 {
		t.Fatalf("%d eggs", n)
	}
	// The same file again is an update of the same egg.
	w.replayWith("A50/import", greeting, nil)
	if n := w.count(`SELECT count(*) FROM eggs.eggs`); n != 4 {
		t.Fatalf("%d eggs after the second import", n)
	}
	w.replay("A51/delete")
	refused(t, w.send("A51/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")

	// By the UUID of an answer, which is not the one of the file.
	uuid := answer(t, w.send("A50/import", w.root, greeting), http.StatusCreated).attributes().text("uuid")
	refused(t, w.send("A52/delete", w.root, nil), http.StatusNotFound, "NotFoundHttpException", "")
	w.replayWith("A52/delete", func(f *coretest.Fixture) {
		f.Request.Path = f.Request.Path[:strings.LastIndex(f.Request.Path, "/")+1] + uuid
	}, nil)
	if n := w.count(`SELECT count(*) FROM eggs.eggs`); n != 3 {
		t.Fatalf("%d eggs after the deletion", n)
	}
	refused(t, w.send("A50/import", w.root, func(f *coretest.Fixture) { f.Request.Body = []byte(`{"meta":{"version":"PLCN_v3"}}`) }),
		http.StatusUnprocessableEntity, "ValidationException", "name")
	if n := w.count(`SELECT count(*) FROM eggs.eggs`); n != 3 {
		t.Fatalf("%d eggs after a refused import", n)
	}
}

// The export in YAML is the file of the recording: the same keys, apart from
// its time and the UUID, and that the icon has its later name image.
func TestExportEggYAML(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedEggs()
	res := w.send("A49/export", w.root, nil)
	recorded := *fixtures()["pelican A49/export"].Response.BodyText
	if res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	keys := func(text string) (out []string) {
		for line := range strings.Lines(text) {
			if name, _, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "'") {
				out = append(out, strings.Trim(name, `"`))
			}
		}
		return out
	}
	if got, want := strings.Join(keys(res.Body.String()), " "), strings.Replace(strings.Join(keys(recorded), " "), " icon ", " image ", 1); got != want {
		t.Errorf("keys\n%s\nwant\n%s", got, want)
	}
}

// A refused import leaves no preview: a user can have only 20 of them, and the
// native import would wait for an hour.
//
// Task: TASK-0529 (S-09)
func TestAttackRefusedImportsLeaveNoPreview(t *testing.T) {
	w := newWorld(t, compat.Pelican)
	w.seedEggs()
	previews := func(when string) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM eggs.import_previews`); n != 0 {
			t.Errorf("%s: %d previews left", when, n)
		}
	}
	for range eggs.MaxOpenPreviews + 1 {
		w.Clock.Advance(3 * time.Second) // the limit of requests is another one
		if res := w.send("A50/import", w.root, nil); res.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
	}
	previews("a file with errors")

	// The confirmation fails when the egg changes at the same time.
	answer(t, w.send("A50/import", w.root, greeting), http.StatusCreated)
	previews("an import")
	changed, pool := false, w.Pool
	w.App.Eggs.Pool = w.TracedPool(func(sql string) {
		if !changed && strings.Contains(sql, "-- name: GetPreview ") {
			changed = true
			if _, err := pool.Exec(context.Background(), `UPDATE eggs.eggs SET version = version + 1`); err != nil {
				t.Errorf("change of the egg: %v", err)
			}
		}
	})
	if res := w.send("A50/import", w.root, greeting); res.Code != http.StatusConflict || !changed {
		t.Errorf("a changed egg: %d %s", res.Code, res.Body)
	}
	previews("a refused confirmation")

	// The client goes away before the confirmation.
	f := fixtures()["pelican A50/import"]
	greeting(&f)
	gone := false
	res := f.Replay(t, func(ctx context.Context, call *core.Call) (core.Reply, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		w.App.Eggs.Pool = w.TracedPool(func(sql string) {
			if strings.Contains(sql, "-- name: GetPreview ") {
				gone = true
				cancel()
			}
		})
		return application.New(w.services).ImportEgg(ctx, call)
	}, func(c *coretest.World) { w.hold(c, w.root, permissions.All()) })
	if res.Code < http.StatusBadRequest || !gone {
		t.Errorf("a request that ended: %d %s", res.Code, res.Body)
	}
	previews("a request that ended")
}
