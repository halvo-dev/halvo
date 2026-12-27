// Package console owns bounded output fanout and readiness detection.
package console

import (
	"bufio"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/halvo/halvo/gen/ws"
)

// Bucket is a deterministic token bucket. Its owner provides synchronization.
type Bucket struct {
	tokens, rate, burst float64
	last                time.Time
}

func NewBucket(rate, burst float64, now time.Time) Bucket {
	return Bucket{tokens: burst, rate: rate, burst: burst, last: now}
}
func (b *Bucket) Allow(now time.Time) bool { return b.AllowN(now, 1) }

// AllowN takes n tokens if the bucket holds at least n.
func (b *Bucket) AllowN(now time.Time, n float64) bool {
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = min(b.burst, b.tokens+elapsed*b.rate)
		b.last = now
	}
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

// setRate changes the rate and burst from now on. Tokens earned so far count
// at the old rate; a smaller burst cuts them.
func (b *Bucket) setRate(rate, burst float64, now time.Time) {
	b.AllowN(now, 0)
	b.rate, b.burst, b.tokens = rate, burst, min(b.tokens, burst)
}

type subscriber struct {
	queue   chan ws.ServerMessage
	dropped int64
	last    time.Time
}
type Pipeline struct {
	mu      sync.Mutex
	now     func() time.Time
	limits  *Limits
	applied limitValues
	bucket  Bucket
	// lines is the backlog, oldest first. dropped counts the slots of its
	// array in front of it (see trim).
	lines        []string
	dropped      int
	bytes        int
	state        ws.ServerStatusState
	clients      map[*subscriber]bool
	throttled    int64
	lastThrottle time.Time
	features     features
	// detached is the console attach state of SPEC-0014 D2.
	detached bool
	// crash is the server's latest exit while that was a crash (SPEC-0017 D2).
	crash *ws.ServerCrashReport
}

// NewPipeline returns an empty pipeline with the default limits.
func NewPipeline(now func() time.Time) *Pipeline { return NewLimitedPipeline(now, nil) }

// NewLimitedPipeline returns an empty pipeline that follows limits; nil keeps
// the defaults.
func NewLimitedPipeline(now func() time.Time, limits *Limits) *Pipeline {
	if now == nil {
		now = time.Now
	}
	v := limits.load()
	return &Pipeline{now: now, limits: limits, applied: v, bucket: NewBucket(float64(v.perSecond), 2*float64(v.perSecond), now()), state: ws.ServerStatusStateOffline, clients: map[*subscriber]bool{}}
}

// applyLimits takes over changed limits. Callers hold p.mu.
func (p *Pipeline) applyLimits(now time.Time) {
	v := p.limits.load()
	if v == p.applied {
		return
	}
	if v.perSecond != p.applied.perSecond {
		p.bucket.setRate(float64(v.perSecond), 2*float64(v.perSecond), now)
	}
	p.applied = v
	p.trim()
}

// spareLines is the number of unused slots the backlog's array may always have.
const spareLines = 256

// trim drops the oldest lines beyond the backlog limits and frees them: a
// dropped slot stays part of the array until the array is replaced, so it
// must not hold its line, and an array much larger than the backlog is
// replaced. Callers hold p.mu.
func (p *Pipeline) trim() {
	n := 0
	for len(p.lines)-n > p.applied.backlog || p.bytes > MaxBacklogBytes {
		p.bytes -= len(p.lines[n])
		n++
	}
	clear(p.lines[:n])
	p.lines = p.lines[n:]
	p.dropped += n
	if p.dropped+cap(p.lines) > 2*len(p.lines)+spareLines {
		p.lines, p.dropped = append(make([]string, 0, len(p.lines)), p.lines...), 0
	}
}

// Subscribe atomically snapshots backlog before registering live delivery.
// The live queue starts with one feature_detected per feature the current
// start already detected (SPEC-0013 D34), so a client that writes the
// backlog and then drains the queue sends them right after the backlog; a
// feature detected later arrives live, never twice. Of a capture feature it
// gets only the latest code, for 15 minutes (D35).
// The crash report of the server's latest exit follows them (SPEC-0017 D2).
// If control state cannot fit, the live channel closes; consumers must
// reconnect and snapshot state instead of keeping a silently stale session.
func (p *Pipeline) Subscribe() (ws.ServerStatusState, []string, <-chan ws.ServerMessage, func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.applyLimits(now)
	s := &subscriber{queue: make(chan ws.ServerMessage, 256), last: now}
	for _, event := range p.detectedEvents(now) { // ≤ 6 of 256 slots
		s.queue <- event
	}
	if p.crash != nil {
		s.queue <- *p.crash
	}
	p.clients[s] = true
	return p.state, append([]string{}, p.lines...), s.queue, func() { p.mu.Lock(); defer p.mu.Unlock(); delete(p.clients, s) }
}

// Tail returns at most the last n lines of the backlog, oldest first. The
// backlog lives in memory: it outlives a stop of the server; after a daemon
// restart it holds what the log of a running container replays. Nil has none.
func (p *Pipeline) Tail(n int) []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.applyLimits(p.now())
	return append([]string{}, p.lines[max(len(p.lines)-max(n, 0), 0):]...)
}

// MaskCodes replaces every sign-in code (SPEC-0013 D35) in a line that leaves
// the memory of the daemon: a code is never stored. It does not depend on the
// features of the server, and masks the whole run of code characters, also one
// that is too long to be captured. A line with a code loses its terminal
// sequences, because they can stand inside the code; every other line stays as
// it is.
func MaskCodes(line string) string {
	shown := visible(line)
	// The target of a link does not show, but it can hold the code.
	withLinks := dropControls(csi.ReplaceAllString(line, ""))
	inText, inAll := len(printedCode.FindAllStringIndex(shown, -1)), len(printedCode.FindAllStringIndex(withLinks, -1))
	switch {
	case inText == 0 && inAll == 0:
		return line
	case inAll > inText:
		shown = withLinks
	}
	return printedCode.ReplaceAllString(shown, "${1}[redacted]")
}

// printedCode finds a code by the text in front of it: the capture patterns of
// the features, and the labels a device sign-in prints a code with.
var printedCode = func() *regexp.Regexp {
	before := []string{`(?i:enter[ _-]code|user[ _-]?code)["']?\s*[:=]\s*["']?`}
	for _, patterns := range featurePatterns {
		for _, p := range patterns {
			if p.Capture != "" {
				before = append(before, regexp.QuoteMeta(p.Contains))
			}
		}
	}
	return regexp.MustCompile(`(` + strings.Join(before, "|") + `)[A-Za-z0-9%-]+`)
}()

// csi are the color and cursor sequences as the feature detection (gen/egg
// FeatureLine) drops them, a malformed one with its last byte. sequences are
// these and all others, with the target of a link.
var (
	csi       = regexp.MustCompile(csiPattern)
	sequences = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|` + csiPattern + `|\x1b[ -/]+[^\x1b]?|\x1b[^\]\[\x1b]`)
)

const csiPattern = `(?:\x1b\[|\x{9b})[0-?]*[ -/]*[^\x1b]?`

// visible is the text of a line without terminal sequences and characters that
// show nothing.
func visible(line string) string { return dropControls(sequences.ReplaceAllString(line, "")) }

func dropControls(line string) string {
	return strings.Map(func(r rune) rune {
		if r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, line)
}

// BufferedLines is the number of console lines in the backlog (the count
// server:crashed reports, never the lines, SPEC-0008 D39). Nil has none.
func (p *Pipeline) BufferedLines() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.lines)
}

// ConsoleState sets the console attach state (SPEC-0014 D2) and sends
// console_state to every client when it changes. Nil does nothing.
func (p *Pipeline) ConsoleState(detached bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.detached == detached {
		return
	}
	p.detached = detached
	p.publish(ws.ServerConsoleState{State: p.consoleState()}, p.now())
}

// Detached reports the console attach state. Nil is attached.
func (p *Pipeline) Detached() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.detached
}

// ConsoleStateMessage is the console_state message of the current attach
// state, which the console API sends on connect (SPEC-0014 D2).
func (p *Pipeline) ConsoleStateMessage() ws.ServerConsoleState {
	if p == nil {
		return ws.ServerConsoleState{State: ws.ServerConsoleStateStateAttached}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return ws.ServerConsoleState{State: p.consoleState()}
}

func (p *Pipeline) consoleState() ws.ServerConsoleStateState {
	if p.detached {
		return ws.ServerConsoleStateStateDetached
	}
	return ws.ServerConsoleStateStateAttached
}

// CrashReport holds the crash that is the server's latest exit for every
// client that connects from now on, and sends it to the connected ones
// (SPEC-0017 D2). The same crash again is not sent twice. Nil forgets it. A
// report that fails the schema counts as none. A nil pipeline does nothing.
func (p *Pipeline) CrashReport(m *ws.ServerCrashReport) {
	if p == nil {
		return
	}
	if m != nil && m.Validate() != nil {
		m = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	known := m != nil && p.crash != nil && p.crash.CrashedAt == m.CrashedAt
	p.crash = m
	if m != nil && !known {
		p.publish(*m, p.now())
	}
}

// Stats sends one stats sample (SPEC-0014 D57) to every client; with no
// client attached it does nothing. A sample that fails the schema is
// dropped. Nil does nothing.
func (p *Pipeline) Stats(m ws.ServerStats) {
	if p == nil || m.Validate() != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.clients) == 0 {
		return
	}
	now := p.now()
	p.publishDueCode(now)
	p.publish(m, now)
}

// PullProgress sends one pull_progress message (SPEC-0014 D13) to every
// client; with no client attached it does nothing. A message that fails
// the schema is dropped. Nil does nothing.
func (p *Pipeline) PullProgress(m ws.ServerPullProgress) {
	if p == nil || m.Validate() != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.clients) == 0 {
		return
	}
	p.publish(m, p.now())
}

// Attached reports whether a console client is subscribed. Nil has none.
func (p *Pipeline) Attached() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.clients) > 0
}

func (p *Pipeline) Status(state ws.ServerStatusState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == state {
		return
	}
	p.state = state
	p.publish(ws.ServerStatus{State: state}, p.now())
}

// Line appends one console line (without its line terminator) and fans it
// out. Egg feature detection runs on the raw line before the throttle, so a
// throttled line is still detected; each match emits feature_detected after
// the line, once per feature per start (a capture feature once per code,
// D35), and nothing else (T-E01).
func (p *Pipeline) Line(line string) { p.line(line, time.Time{}) }

// line is Line for a line printed at at; zero is now.
func (p *Pipeline) line(line string, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if at.IsZero() {
		at = now
	}
	defer p.publishDueCode(now)
	if matched := p.detectFeatures(line, at, now); matched != nil {
		defer func() {
			for _, id := range matched {
				p.publish(ws.ServerFeatureDetected{Feature: id}, now)
			}
		}()
	}
	p.output(line, now)
}

// DaemonLine appends one line the daemon wrote itself. It passes the same
// throttle and bounds as server output but no egg feature detection, because
// its text can come from a registry (TASK-0560). It never blocks on a client.
// Nil does nothing.
func (p *Pipeline) DaemonLine(line string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.output(line, p.now())
}

// output throttles, stores and publishes one line. Callers hold p.mu.
func (p *Pipeline) output(line string, now time.Time) {
	p.applyLimits(now)
	if !p.bucket.Allow(now) {
		p.throttled++
		if now.Sub(p.lastThrottle) >= time.Second {
			p.publish(ws.ServerNotice{Code: ws.ServerNoticeCodeOutputThrottled, Count: p.throttled}, now)
			p.throttled = 0
			p.lastThrottle = now
		}
		return
	}
	line = strings.ToValidUTF8(line, "�")
	if len(line) > 65536 {
		line = line[:65536]
		for !utf8.ValidString(line) {
			line = line[:len(line)-1]
		}
		line = strings.Clone(line) // do not keep the cut part in memory
	}
	if len(p.lines) == cap(p.lines) {
		p.dropped = 0 // append moves the backlog to a new array
	}
	p.lines = append(p.lines, line)
	p.bytes += len(line)
	p.trim()
	p.publish(ws.ServerOutput{Lines: []string{line}}, now)
}

func (p *Pipeline) publish(message ws.ServerMessage, now time.Time) {
	for s := range p.clients {
		if s.dropped > 0 && now.Sub(s.last) >= time.Second {
			select {
			case s.queue <- ws.ServerNotice{Code: ws.ServerNoticeCodeOutputDropped, Count: s.dropped}:
				s.dropped = 0
				s.last = now
			default:
			}
		}
		select {
		case s.queue <- message:
		default:
			switch message.(type) {
			case ws.ServerStatus, ws.ServerConsoleState, ws.ServerFeatureDetected, ws.ServerCrashReport:
				// Output remains lossy and nonblocking. Control state is
				// repaired by the API's reconnect/resnapshot path, even if
				// this is the final event and no drop notice can follow.
				delete(p.clients, s)
				close(s.queue)
			default:
				s.dropped++
			}
		}
	}
}

// Scan detects readiness before the output throttle. Overlong lines are bounded
// and drained, so a malicious line cannot stop subsequent output or readiness.
func (p *Pipeline) Scan(r io.Reader, detector *Detector, ready func()) error {
	return p.scan(r, time.Time{}, detector, ready)
}

// Replay is Scan for a part of the container log that starts at since (see
// ReplayPart): the lifetime of a sign-in code in it counts from since.
func (p *Pipeline) Replay(r io.Reader, since time.Time, detector *Detector, ready func()) error {
	return p.scan(r, since, detector, ready)
}

func (p *Pipeline) scan(r io.Reader, at time.Time, detector *Detector, ready func()) error {
	reader := bufio.NewReaderSize(r, 65536)
	var once sync.Once
	for {
		part, err := reader.ReadSlice('\n')
		line := append([]byte{}, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = reader.ReadSlice('\n')
			}
		}
		if len(line) > 0 {
			value := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
			if ready != nil && detector.Match(value) {
				once.Do(ready)
			}
			p.line(value, at)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}
