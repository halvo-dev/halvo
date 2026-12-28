package api

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"

	gen "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/activity"
	"github.com/halvo/halvo/internal/daemon/store"
	"github.com/halvo/halvo/internal/shared/tokens"
	"google.golang.org/protobuf/proto"
)

// The planted secrets of SPEC-0008 AC-23: a password that is not a hidden
// variable (so no redactor knows it) and a token-bearing URL.
const (
	plantedPassword = "Tr0ub4dor-planted-7f3e" //nolint:gosec // the planted test secret the AC-23 scan looks for
	plantedURL      = "https://hooks.example.com/api/webhooks/123/planted-token-9c1d"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) Bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]byte{}, l.b.Bytes()...)
}

// SPEC-0008 AC-23 (daemon part), D39, D54, S-13: a console command and a
// crash whose console backlog holds a planted password and a token URL
// leave neither in the ActivityBatch bytes, the store's rows (the raw SQLite
// files) or the daemon logs; the events carry only length/source and
// exit_code/exit_reason/buffered_line_count.
// AC: SPEC-0008 AC-23
func TestConsoleCommandAndCrashActivityCarryNoConsoleText(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(context.Background(), dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var logs lockedBuffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	recorder := &activity.Recorder{Sink: db, Logger: logger}
	line := "login admin " + plantedPassword + " " + plantedURL
	var serverID string
	synctest.Test(t, func(t *testing.T) {
		h := newSocketHarness(t)
		defer h.close()
		serverID = h.serverID
		h.handler.Activity = recorder
		c := h.dial(t)
		defer func() { _ = c.CloseNow() }()
		auth(t, h, c, []string{tokens.PermConsoleCommand})
		send(t, c, ws.ClientCommand{Line: line})
		if output, ok := read(t, c).(ws.ServerOutput); !ok || output.Lines[0] != "echo: "+line {
			t.Fatal(output)
		}
		// A refused command records nothing.
		h.backend.offline = true
		send(t, c, ws.ClientCommand{Line: "refused " + plantedPassword})
		if e, ok := read(t, c).(ws.ServerError); !ok || e.Code != ws.ServerErrorCodeServerNotRunning {
			t.Fatal(e)
		}
		synctest.Wait() // the socket stores the command next to its loop
		// The server then crashes with the secret in its console backlog.
		h.backend.pipeline.Line("Exception: password=" + plantedPassword + " url=" + plantedURL)
		recorder.Crashed(context.Background(), h.serverID, 1, activity.ExitExited, h.backend.pipeline.BufferedLines(), "")
	})
	batch, _, err := db.ActivityBatch(context.Background())
	if err != nil || batch == nil {
		t.Fatal("no activity batch", err)
	}
	if len(batch.GetEvents()) != 2 {
		t.Fatalf("want the command and the crash, got %d events", len(batch.GetEvents()))
	}
	command, crash := batch.GetEvents()[0], batch.GetEvents()[1]
	cv, _ := activity.Values(command)
	xv, _ := activity.Values(crash)
	if command.GetEvent() != string(gen.ServerConsoleCommand) || len(cv) != 2 || cv["length"] != int64(len(line)) || cv["source"] != "websocket" || command.GetServerId() != serverID || command.GetUserId() == "" {
		t.Fatalf("console event: %v %v", command, cv)
	}
	if crash.GetEvent() != string(gen.ServerCrashed) || len(xv) != 3 || xv["exit_code"] != int64(1) || xv["exit_reason"] != "exited" || xv["buffered_line_count"] != int64(2) {
		t.Fatalf("crash event: %v", xv)
	}
	wire, err := proto.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	var stored []byte
	for _, name := range []string{"daemon.db", "daemon.db-wal"} {
		if b, e := os.ReadFile(filepath.Join(dir, name)); e == nil { //nolint:gosec // fixed store file names in t.TempDir
			stored = append(stored, b...)
		}
	}
	// Positive control: the raw store bytes do contain the events.
	if !bytes.Contains(stored, []byte(serverID)) || !bytes.Contains(wire, []byte(serverID)) {
		t.Fatal("scan control failed: the stored events are not visible to the scan")
	}
	for what, b := range map[string][]byte{"ActivityBatch bytes": wire, "store rows": stored, "daemon logs": logs.Bytes()} {
		for _, planted := range []string{plantedPassword, plantedURL, "planted-token"} {
			if bytes.Contains(b, []byte(planted)) {
				t.Errorf("%s contain the planted %q", what, planted)
			}
		}
	}
}
