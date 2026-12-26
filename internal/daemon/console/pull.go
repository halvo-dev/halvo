package console

import (
	"context"
	"strings"
	"time"
	"unicode"

	"github.com/halvo/halvo/internal/shared/units"
)

// Bounds of the image pull progress in a server's output (TASK-0560).
const (
	// PullInterval is the shortest time between two progress lines.
	PullInterval = 3 * time.Second
	// MaxPullText is the longest progress text in bytes.
	MaxPullText = 200
)

// PullOutput turns the progress of one image pull into output lines: the
// first message at once, then at most one line per PullInterval, and the
// result at the end. The text comes from the registry, so it is reduced to
// printable characters and cut to MaxPullText (S-07). It is used by the one
// goroutine that reads the pull. A nil PullOutput drops everything.
type PullOutput struct {
	write func(text string)
	now   func() time.Time
	last  time.Time
	held  string
}

// NewPullOutput writes the lines through write, which must not wait for a
// client: it runs between two reads of the pull. A nil now is time.Now.
func NewPullOutput(write func(text string), now func() time.Time) *PullOutput {
	if now == nil {
		now = time.Now
	}
	return &PullOutput{write: write, now: now}
}

// Progress reports one message of the pull: the layer it is about, its
// status and the bytes done of total (zero or less: unknown).
func (o *PullOutput) Progress(id, status string, current, total int64) {
	if o == nil {
		return
	}
	now := o.now()
	due := o.last.IsZero() || now.Sub(o.last) >= PullInterval
	text := pullText(id, status, current, total)
	if text == "" {
		return
	}
	if !due {
		o.held = text
		return
	}
	o.write(text)
	o.last, o.held = now, ""
}

// Done ends the output: the last message that was held back and, for a failed
// pull, a fixed line. The registry's error text is not shown.
func (o *PullOutput) Done(err error) {
	if o == nil {
		return
	}
	if o.held != "" {
		o.write(o.held)
		o.held = ""
	}
	if err != nil {
		o.write("failed")
	}
}

func pullText(id, status string, current, total int64) string {
	status = printable(status, MaxPullText)
	if status == "" {
		return ""
	}
	var progress string
	if current > 0 {
		progress = " " + units.Bound(current)
		if total > 0 {
			progress += " / " + units.Bound(total)
		}
	}
	if id = printable(id, 64); id != "" {
		status = id + ": " + status
	}
	return printable(status, MaxPullText-len(progress)) + progress
}

// printable keeps at most limit bytes of s. Every control, format and line
// separator character becomes a space, so no text can start a new line, send
// a terminal sequence or reorder the line.
func printable(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsPrint(r) {
			r = ' '
		}
		if b.Len()+len(string(r)) > limit {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

type pullOutputKey struct{}

// WithPullOutput hands the output of the server that asked for an image to the
// engine that pulls it. It is bound to this one request: another server that
// waits for the same image has its own context and gets none of the lines.
func WithPullOutput(ctx context.Context, o *PullOutput) context.Context {
	return context.WithValue(ctx, pullOutputKey{}, o)
}

// PullOutputFrom returns the output of WithPullOutput, or nil.
func PullOutputFrom(ctx context.Context) *PullOutput {
	o, _ := ctx.Value(pullOutputKey{}).(*PullOutput)
	return o
}
