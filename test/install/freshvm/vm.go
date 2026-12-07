package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// vm runs root shell scripts in the guest through the ssh wrapper of
// fresh-vm.sh (`vm-ssh`), which copies the script to a file and runs it
// with `sudo bash`, standard input closed. Scripts never carry a secret on
// a command line: the enrollment token travels inside the script on ssh's
// encrypted stdin and is written 0600.
type vm struct {
	ssh string
	log io.Writer
	// redact removes secrets (the setup code) from what is logged.
	redact []*regexp.Regexp
}

type result struct {
	Out  string
	Code int
}

func (v *vm) clean(s string) string {
	for _, re := range v.redact {
		s = re.ReplaceAllString(s, "${1}[redacted]")
	}
	return s
}

// secret redacts s from everything logged or returned in errors.
func (v *vm) secret(s string) {
	if v == nil || s == "" {
		return
	}
	v.redact = append(v.redact, regexp.MustCompile("()"+regexp.QuoteMeta(s)))
}

// run executes script as root in the guest. A non-zero exit is not an
// error; the caller checks Code.
func (v *vm) run(ctx context.Context, what, script string, timeout time.Duration) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, v.ssh) //nolint:gosec // the run's own wrapper
	cmd.Stdin = strings.NewReader(script)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	start := time.Now()
	err := cmd.Run()
	res := result{Out: buf.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && ctx.Err() == nil:
		res.Code = exit.ExitCode()
	default:
		res.Code = -1
		err = errors.Join(err, ctx.Err())
		_, _ = fmt.Fprintf(v.log, "\n===== %s (execution error, %s)\n%s", what, time.Since(start).Round(time.Second), v.clean(res.Out))
		return res, fmt.Errorf("%s: %w (output: %s)", what, err, tail(v.clean(res.Out), 40))
	}
	_, _ = fmt.Fprintf(v.log, "\n===== %s (exit %d, %s)\n%s", what, res.Code, time.Since(start).Round(time.Second), v.clean(res.Out))
	return res, nil
}

// must runs script and fails on a non-zero exit.
func (v *vm) must(ctx context.Context, what, script string, timeout time.Duration) (string, error) {
	res, err := v.run(ctx, what, script, timeout)
	if err != nil {
		return "", err
	}
	if res.Code != 0 {
		return res.Out, fmt.Errorf("%s: exit %d:\n%s", what, res.Code, tail(v.clean(res.Out), 40))
	}
	return res.Out, nil
}

// tail returns the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// shellQuote quotes s for bash.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// copyFile copies src to dst (the served layout swaps channel files).
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src) //nolint:gosec // the run's layout
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil { //nolint:gosec // public release layout
		return err
	}
	return os.Rename(tmp, dst)
}
