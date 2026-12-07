package platform

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

// TASK-0013: halvod logged nothing in the first E2E run.
func TestNewLoggerWritesInfoAndAbove(t *testing.T) {
	var out bytes.Buffer
	l := NewLogger(&out)
	l.Debug("hidden")
	l.Info("panel link connected", "node_id", "node_x")
	l.Warn("command failed", "error_code", "runtime_failed")
	got := out.String()
	if strings.Contains(got, "hidden") {
		t.Fatalf("debug record written: %s", got)
	}
	for _, want := range []string{`"level":"INFO","msg":"panel link connected","node_id":"node_x"`, `"level":"WARN","msg":"command failed"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("log %q does not contain %q", got, want)
		}
	}
}

// GA-16: the daemon's process loggers scrub credentials that untyped
// foreign errors embed (S-13), like the panel's, on both outputs of D6.
func TestDaemonLoggersRedactForeignCredentials(t *testing.T) {
	const leak = "s3cr3t-Backup-Pass"
	logAll := func(l interface {
		Warn(string, ...any)
	}) {
		l.Warn("backup upload failed",
			"error", errors.New("Put \"https://user:"+leak+"@s3.example/bucket?X-Amz-Signature="+leak+"\": EOF"),
			"password", leak)
	}
	var plain bytes.Buffer
	logAll(NewLogger(&plain))
	var configured bytes.Buffer
	l, closer, err := ConfigureLogger(&configured, "", slog.LevelInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closer.Close() }()
	logAll(l)
	for name, out := range map[string]string{"NewLogger": plain.String(), "ConfigureLogger": configured.String()} {
		if strings.Contains(out, leak) || !strings.Contains(out, "[redacted]") || !strings.Contains(out, "s3.example") {
			t.Fatalf("%s: %s", name, out)
		}
	}
}
