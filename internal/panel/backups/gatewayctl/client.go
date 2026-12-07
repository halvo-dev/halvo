package gatewayctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotApplied is returned when the helper refused or failed a request, or
// did not answer in time.
var ErrNotApplied = errors.New("gatewayctl: the gateway request was not applied")

// Client queues requests for the root helper (the panel and the gateway
// proxy, user halvo).
type Client struct {
	// Spool, Temp and Results default to SpoolDir, TempDir and ResultDir.
	Spool, Temp, Results string
	// Timeout bounds the wait for the helper's result (default 60 s).
	Timeout time.Duration
	// Wait waits d between result checks (default a timer); tests inject
	// one, so nothing sleeps.
	Wait func(ctx context.Context, d time.Duration) error
}

// pollEvery is the interval between result checks.
const pollEvery = 100 * time.Millisecond

func (c Client) dirs() (spool, temp, results string) {
	spool, temp, results = c.Spool, c.Temp, c.Results
	if spool == "" {
		spool = SpoolDir
	}
	if temp == "" {
		temp = TempDir
	}
	if results == "" {
		results = ResultDir
	}
	return spool, temp, results
}

// Do queues r and waits for the helper's result: nil only when the helper
// ran the systemctl operation successfully.
func (c Client) Do(ctx context.Context, r Request) error {
	if err := r.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	name, err := newName()
	if err != nil {
		return err
	}
	spool, temp, results := c.dirs()
	if err := publish(spool, temp, name, data); err != nil {
		return err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := c.Wait
	if wait == nil {
		wait = timerWait
	}
	for {
		res, err := readResult(results, name)
		if err == nil {
			if res == ResultOK {
				return nil
			}
			return fmt.Errorf("%w: %s", ErrNotApplied, res)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %w", ErrNotApplied, err)
		}
		if err := wait(ctx, pollEvery); err != nil {
			return fmt.Errorf("%w: no answer from halvo-gateway.service: %w", ErrNotApplied, err)
		}
	}
}

// publish writes data to temp/name.json (O_EXCL, fsync) and renames it into
// spool, so the spool only ever holds complete requests.
func publish(spool, temp, name string, data []byte) error {
	tmpRoot, err := os.OpenRoot(temp)
	if err != nil {
		return fmt.Errorf("gatewayctl: request directory: %w", err)
	}
	defer func() { _ = tmpRoot.Close() }()
	file := name + ".json"
	f, err := tmpRoot.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return fmt.Errorf("gatewayctl: create request: %w", err)
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = tmpRoot.Remove(file)
		return fmt.Errorf("gatewayctl: write request: %w", err)
	}
	if err := os.Rename(filepath.Join(temp, file), filepath.Join(spool, file)); err != nil {
		_ = tmpRoot.Remove(file)
		return fmt.Errorf("gatewayctl: queue request: %w", err)
	}
	if d, err := os.Open(spool); err == nil { //nolint:gosec // the fixed spool directory
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// readResult reads the helper's result of name (a short word).
func readResult(dir, name string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b := make([]byte, 64)
	n, err := f.Read(b)
	if err != nil && n == 0 {
		return "", fmt.Errorf("gatewayctl: result: %w", err)
	}
	return strings.TrimSpace(string(b[:n])), nil
}

func timerWait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
