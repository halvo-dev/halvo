package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const portConsoleTimeout = 30 * time.Second

// waitPortConsole is shared with the Linux root fixture so its failure
// path can be exercised without Docker, root or a network namespace.
func waitPortConsole(ctx context.Context, lines <-chan string, prefix string) (string, error) {
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return "", fmt.Errorf("console closed before %q", prefix)
			}
			if strings.HasPrefix(line, prefix) {
				return line, nil
			}
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for console prefix %q: %w", prefix, ctx.Err())
		}
	}
}

// TASK-0418 AC-02: a silent container must fail at the command deadline,
// even if no console line arrives. Virtual time keeps this deterministic.
func TestWaitPortConsoleDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), portConsoleTimeout)
		defer cancel()
		start := time.Now()
		_, err := waitPortConsole(ctx, make(chan string), "egress ")
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `console prefix "egress "`) {
			t.Fatalf("silent console: %v", err)
		}
		if elapsed := time.Since(start); elapsed != portConsoleTimeout {
			t.Fatalf("failed after %s, want %s", elapsed, portConsoleTimeout)
		}
		t.Logf("silent console failed after %s: %v", time.Since(start), err)
	})
}

func TestWaitPortConsole(t *testing.T) {
	lines := make(chan string, 2)
	lines <- "unrelated"
	lines <- "listen ok"
	close(lines)
	if got, err := waitPortConsole(t.Context(), lines, "listen "); err != nil || got != "listen ok" {
		t.Fatalf("matching console: %q, %v", got, err)
	}
	if _, err := waitPortConsole(t.Context(), lines, "dial "); err == nil || !strings.Contains(err.Error(), "console closed") {
		t.Fatalf("closed console: %v", err)
	}
}
