package install

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Install log reading and the live install output of SPEC-0014 D19, D48,
// D60: the full log of the last install with hidden values redacted (the
// log file is written through the redactor, SPEC-0002 D41) and its live
// lines for the install stream.

// Install states of the install stream (contracts/ws install_state).
const (
	StateNone      = "none"
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
)

// Finish markers: the daemon appends one to the log when the install ends,
// so the state of the last install survives a daemon restart.
const (
	SucceededMarker = "[halvo] install succeeded"
	FailedMarker    = "[halvo] install failed"
)

// PullPrefix starts every image pull line of an install log and of a console
// (TASK-0560). It is no prefix of a finish marker, nor the other way round.
const PullPrefix = "[halvo] image pull: "

// PullProgress appends one progress line of the installer image's pull. The
// text can come from a registry: it always follows PullPrefix on one line, so
// it forges no header and no marker, and hidden values are redacted.
func (l *Log) PullProgress(text string) error {
	text = strings.NewReplacer("\n", " ", "\r", " ").Replace(text)
	return l.line(PullPrefix + l.lines.r.Redact(text))
}

// MaxFullLogBytes bounds a full-log read (D19: ≤ 16 MiB; the log itself
// stops at MaxLogBytes).
const MaxFullLogBytes = 16 << 20

// ErrNoLog: the server has no install log (D48: install_log_missing).
var ErrNoLog = errors.New("install: no install log")

// Event is one install-stream event: a state change or one redacted log
// line ending at byte offset End of the attempt's log.
type Event struct {
	CommandID string
	State     string // set on a state change
	Line      string
	End       int64
}

// Stream fans the live install output out to the install stream's clients
// (D60). It holds no domain state: a client reads the backlog from the log
// file and then the live events whose End lies beyond it.
type Stream struct {
	mu      sync.Mutex
	servers map[string]*streamServer
}

type streamServer struct {
	command string
	running bool
	// finished is the last command that ended.
	finished string
	subs     map[chan Event]bool
}

// subscriberQueue bounds one client's queue; a client that cannot keep up
// loses events (the log file still has them).
const subscriberQueue = 1024

func (s *Stream) server(id string) *streamServer {
	if s.servers == nil {
		s.servers = map[string]*streamServer{}
	}
	st := s.servers[id]
	if st == nil {
		st = &streamServer{subs: map[chan Event]bool{}}
		s.servers[id] = st
	}
	return st
}

func (st *streamServer) publish(e Event) {
	for ch := range st.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// Begin marks an install attempt running. An attempt that already finished
// stays finished: the goroutine that reports its output can come later than a
// quarantine or a deletion that ended it. Nil does nothing.
func (s *Stream) Begin(serverID, commandID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.server(serverID)
	if st.finished == commandID {
		return
	}
	st.command, st.running = commandID, true
	st.publish(Event{CommandID: commandID, State: StateRunning})
}

// Line publishes one redacted log line of the running attempt. Nil does
// nothing.
func (s *Stream) Line(serverID, commandID, line string, end int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.server(serverID)
	if !st.running || st.command != commandID {
		return
	}
	st.publish(Event{CommandID: commandID, Line: line, End: end})
}

// Finish marks the attempt ended. Nil does nothing.
func (s *Stream) Finish(serverID, commandID string, succeeded bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.server(serverID)
	st.command, st.running, st.finished = commandID, false, commandID
	state := StateFailed
	if succeeded {
		state = StateSucceeded
	}
	st.publish(Event{CommandID: commandID, State: state})
}

// Subscribe registers a client; running and command are the current attempt
// as far as this process saw it.
func (s *Stream) Subscribe(serverID string) (running bool, command string, events <-chan Event, unsubscribe func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.server(serverID)
	ch := make(chan Event, subscriberQueue)
	st.subs[ch] = true
	return st.running, st.command, ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(st.subs, ch)
	}
}

// Running reports whether this process runs an install of serverID.
func (s *Stream) Running(serverID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.servers[serverID]
	return st != nil && st.running
}

// Latest returns the log of serverID's last install attempt (command IDs
// are UUIDv7, so the greatest one is the newest attempt).
func Latest(dir, serverID string) (path, commandID string, err error) {
	if dir == "" || !ids.Valid(ids.Server, serverID) {
		return "", "", ErrNoLog
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", ErrNoLog
	}
	if err != nil {
		return "", "", err
	}
	prefix := serverID + "-"
	for _, e := range entries {
		name := e.Name()
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		id, ok := strings.CutSuffix(rest, ".log")
		if !ok || !ids.Valid(ids.Command, id) {
			continue
		}
		if id > commandID {
			commandID = id
		}
	}
	if commandID == "" {
		return "", "", ErrNoLog
	}
	return filepath.Join(dir, prefix+commandID+".log"), commandID, nil
}

// FinishedState reads the finish marker at the end of a log: succeeded,
// failed, or "" when the attempt has none (still running, or interrupted
// before the daemon could write it).
func FinishedState(tail []byte) string {
	text := strings.TrimRight(string(tail), "\n")
	last := text
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		last = text[i+1:]
	}
	switch {
	case last == SucceededMarker:
		return StateSucceeded
	case strings.HasPrefix(last, FailedMarker):
		return StateFailed
	}
	return ""
}

// AppendMarker writes the finish marker of an ended attempt to its log.
func AppendMarker(path string, succeeded bool, code string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600) //nolint:gosec // daemon path from LogPath
	if err != nil {
		return err
	}
	line := SucceededMarker
	if !succeeded {
		line = FailedMarker + ": " + code
	}
	_, err = f.WriteString(line + "\n")
	return errors.Join(err, f.Sync(), f.Close())
}
