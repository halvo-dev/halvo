package api

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/daemon/install"
)

// Install stream message bounds (contracts/ws ServerInstallOutput: ≤ 256
// lines of ≤ 64 KiB each); one backlog frame also stays ≤ 256 KiB.
const (
	installFrameLines = 256
	installLineBytes  = 65536
	installFrameBytes = 256 << 10
)

// installSubscribe returns the messages a new install-stream client gets
// first (install_state, then the backlog of the running or last install as
// install_output) and the live queue. It subscribes before it reads the
// log, and the live queue skips every line the backlog already holds (by
// the line's end offset in the same attempt's log), so no line is lost or
// sent twice.
func (c *Console) installSubscribe(ctx context.Context, serverID string) ([]ws.ServerMessage, <-chan ws.ServerMessage, func(), error) {
	stream := c.Installs
	if stream == nil {
		stream = &install.Stream{}
	}
	running, current, events, unsubscribe := stream.Subscribe(serverID)
	path, commandID, err := install.Latest(c.InstallLogDir, serverID)
	if err != nil && !errors.Is(err, install.ErrNoLog) {
		unsubscribe()
		return nil, nil, nil, err
	}
	var data []byte
	if err == nil {
		data, err = readLog(path)
		if errors.Is(err, os.ErrNotExist) {
			commandID, err = "", nil
		}
		if err != nil {
			unsubscribe()
			return nil, nil, nil, err
		}
	}
	state := install.StateNone
	switch {
	case running && (current == commandID || commandID == ""):
		state = install.StateRunning
	case commandID != "":
		state = install.FinishedState(data)
		if state == "" {
			// No marker: interrupted before the daemon could write one, or
			// a log from before the marker existed.
			state = install.StateFailed
		}
	}
	initial := []ws.ServerMessage{ws.ServerInstallState{State: ws.ServerInstallStateState(state)}}
	initial = append(initial, installFrames(data)...)
	end := int64(len(data))
	live := make(chan ws.ServerMessage, 256)
	done := make(chan struct{})
	go func() {
		defer close(live)
		for {
			var e install.Event
			select {
			case e = <-events:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
			var m ws.ServerMessage
			switch {
			case e.State != "":
				m = ws.ServerInstallState{State: ws.ServerInstallStateState(e.State)}
			case e.CommandID == commandID && e.End <= end:
				continue // already in the backlog
			default:
				m = ws.ServerInstallOutput{Lines: []string{boundLine(e.Line)}}
			}
			select {
			case live <- m:
			default: // a client that cannot keep up loses live lines
			}
		}
	}()
	return initial, live, func() { unsubscribe(); close(done) }, nil
}

// readLog reads at most install.MaxFullLogBytes of a log, cut back to the
// last complete line.
func readLog(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // --install-log-dir and validated IDs (install.Latest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, install.MaxFullLogBytes))
	if err != nil {
		return nil, err
	}
	if i := strings.LastIndexByte(string(data), '\n'); i >= 0 {
		data = data[:i+1]
	} else {
		data = nil
	}
	return data, nil
}

// installFrames splits a log into install_output messages.
func installFrames(data []byte) []ws.ServerMessage {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return nil
	}
	var out []ws.ServerMessage
	var lines []string
	size := 0
	for _, line := range strings.Split(text, "\n") {
		line = boundLine(line)
		if len(lines) == installFrameLines || (len(lines) > 0 && size+len(line) > installFrameBytes) {
			out = append(out, ws.ServerInstallOutput{Lines: lines})
			lines, size = nil, 0
		}
		lines = append(lines, line)
		size += len(line)
	}
	return append(out, ws.ServerInstallOutput{Lines: lines})
}

// boundLine makes a log line a valid message line: valid UTF-8, ≤ 64 KiB.
func boundLine(line string) string {
	line = strings.ToValidUTF8(line, "�")
	if len(line) > installLineBytes {
		line = line[:installLineBytes]
		for !utf8.ValidString(line) {
			line = line[:len(line)-1]
		}
	}
	return line
}
