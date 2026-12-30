package cli_test

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/halvo/halvo/internal/panel/cli"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/config"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// The listener of the panel tells its clients to send no more than its receive
// buffers hold.
//
// Task: TASK-0752 AC-01 (S-07, S-08)
func TestServeLimitsTheReceiveBuffers(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	env := map[string]string{config.EnvDatabaseURL: p.DBURL.Reveal(), config.EnvMasterKeyFile: p.KeyPath, config.EnvPublicURL: "https://halvo-buffer-test.invalid"}
	ctx, cancel := context.WithCancel(t.Context())
	ready, done := make(chan string, 1), make(chan int, 1)
	go func() {
		done <- cli.Main(ctx, []string{"serve", "--dev", "--listen", "127.0.0.1:0"}, cli.IO{Env: func(k string) string { return env[k] }, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard, Ready: func(address string) { ready <- address }})
	}()
	defer func() { cancel(); <-done }()
	var address string
	select {
	case address = <-ready:
	case code := <-done:
		done <- code
		t.Fatalf("serve aborted: %d", code)
	case <-time.After(20 * time.Second):
		t.Fatal("serve never became ready")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := conn.Write([]byte(http2.ClientPreface)); err != nil {
		t.Fatal(err)
	}
	frames := http2.NewFramer(conn, conn)
	if err := frames.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	request, connection := 0, 65535 // a connection starts with that much
	for request == 0 || connection == 65535 {
		f, err := frames.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if v, ok := f.Value(http2.SettingInitialWindowSize); ok {
				request = int(v)
			}
		case *http2.WindowUpdateFrame:
			connection += int(f.Increment)
		}
	}
	if request != httpserver.PanelRequestBuffer || connection != httpserver.PanelConnectionBuffer {
		t.Fatalf("a request may send %d bytes and a connection %d", request, connection)
	}
}
