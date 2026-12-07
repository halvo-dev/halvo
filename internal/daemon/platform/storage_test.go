package platform

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/legacyvolume"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Review F1: rows a pre-fix build wrote for quota self binds on a
// loop-backed servers filesystem ("legacy image missing" at every start)
// are dropped once the detection finds no legacy evidence; rows with
// evidence, rows that touched data and rows of unknown servers stay.
func TestDropStaleMigrations(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	id := func() string { return ids.New(ids.Server) }
	stale, staleStopping, staleFailed, image, record, copying, mounted, unknown, unreadable := id(), id(), id(), id(), id(), id(), id(), id(), id()
	rows := map[string]*store.Migration{
		stale:         {Phase: "detected"},
		staleStopping: {Phase: "stopping"},
		staleFailed:   {Phase: "failed", ErrorCode: "storage_failed"},
		image:         {Phase: "failed", ErrorCode: "storage_failed", Image: "/v/" + image + ".img"},
		record:        {Phase: "detected"},
		copying:       {Phase: "copying", Source: "/s", Staging: "/st", Reservation: 1 << 20},
		mounted:       {Phase: "failed", Source: "/state/migration/x/src"},
		unknown:       {Phase: "detected"},
		unreadable:    {Phase: "failed", ErrorCode: "storage_failed"},
	}
	for k, m := range rows {
		if err = db.SetMigration(ctx, k, m); err != nil {
			t.Fatal(err)
		}
	}
	var servers []*store.Server
	for _, k := range []string{stale, staleStopping, staleFailed, image, record, copying, mounted, unreadable} {
		servers = append(servers, &store.Server{ID: k, VolumeReady: true, DataDir: k != record})
	}
	migrations, err := db.Migrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	// R1: an image that could not be checked keeps the row.
	legacy := []legacyvolume.Legacy{{ServerID: image, Image: "/v/" + image + ".img"}, {ServerID: unreadable, ImageUnknown: true}}
	if err = dropStaleMigrations(ctx, db, slog.New(slog.NewTextHandler(&log, nil)), migrations, servers, legacy); err != nil {
		t.Fatal(err)
	}
	left, err := db.Migrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{stale, staleStopping, staleFailed} {
		if left[k] != nil || migrations[k] != nil {
			t.Errorf("stale row %s kept", k)
		}
		if !strings.Contains(log.String(), "server_id="+k) {
			t.Errorf("drop of %s not logged: %s", k, log.String())
		}
	}
	for _, k := range []string{image, record, copying, mounted, unknown, unreadable} {
		if left[k] == nil || migrations[k] == nil {
			t.Errorf("row %s dropped", k)
		}
	}
}
