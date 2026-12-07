package tlsacme_test

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/tlsacme"
)

// helperEnv names the certificate directory of a helper process.
const helperEnv = "HALVO_TLSACME_HELPER_DIR"

// TestHelperProcess is the panel start of TestConcurrentStartsShareOnePair
// in its own process; without helperEnv it does nothing.
func TestHelperProcess(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		return
	}
	fmt.Println("ready")
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: filepath.Join(dir, "tls"), Hosts: []string{"staging.example.net"}})
	if err != nil {
		fmt.Println("error", err)
		os.Exit(3)
	}
	fmt.Println("fp", m.SelfSignedFingerprintFor("staging.example.net"))
	os.Exit(0)
}

// TASK-0323 review B1: panel processes starting at once (an update) all
// wait for the directory lock, and exactly one additional pair is created
// for the new host; every process serves the same certificate for it, and
// the pair loads. The helpers start while the test holds the lock, so all
// of them contend at the same moment.
func TestConcurrentStartsShareOnePair(t *testing.T) {
	dir := t.TempDir()
	tlsDir := filepath.Join(dir, "tls")
	if _, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: tlsDir, Hosts: []string{"203.0.113.7"}}); err != nil {
		t.Fatal(err)
	}
	unlock, err := tlsacme.LockDir(tlsDir)
	if err != nil {
		t.Fatal(err)
	}
	const n = 6
	type result struct {
		out bytes.Buffer
		err error
	}
	results := make([]*result, n)
	done := make(chan int, n)
	for i := range n {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1") //nolint:gosec // the test binary itself
		cmd.Env = append(os.Environ(), helperEnv+"="+dir)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		r := &result{}
		results[i] = r
		sc := bufio.NewScanner(stdout)
		if !sc.Scan() || sc.Text() != "ready" {
			t.Fatalf("helper %d did not start: %q", i, sc.Text())
		}
		go func() {
			for sc.Scan() {
				r.out.WriteString(sc.Text() + "\n")
			}
			r.err = cmd.Wait()
			done <- i
		}()
	}
	// While the lock is held no helper gets past New.
	select {
	case i := <-done:
		unlock()
		t.Fatalf("helper %d finished while the directory was locked: %s %v", i, results[i].out.String(), results[i].err)
	case <-time.After(500 * time.Millisecond):
	}
	unlock()
	for range n {
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatal("a helper did not finish")
		}
	}
	var fp string
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("helper %d: %v %s", i, r.err, r.out.String())
		}
		line := ""
		for l := range strings.SplitSeq(r.out.String(), "\n") {
			if strings.HasPrefix(l, "fp ") {
				line = strings.TrimPrefix(l, "fp ")
			}
		}
		if line == "" || (fp != "" && line != fp) {
			t.Fatalf("helper %d served %q, another %q", i, line, fp)
		}
		fp = line
	}
	m, err := tlsacme.New(tlsacme.Config{CacheDir: filepath.Join(dir, "acme"), SelfSignedDir: tlsDir, Hosts: []string{"staging.example.net"}})
	if err != nil || m.SelfSignedFingerprintFor("staging.example.net") != fp {
		t.Fatalf("after the helpers: %v", err)
	}
	for _, pattern := range []string{"self-signed-3*", "*.broken-*", "*.tmp*"} {
		if extra, _ := filepath.Glob(filepath.Join(tlsDir, pattern)); len(extra) != 0 {
			t.Fatalf("unexpected files %v", extra)
		}
	}
}

// TASK-0323 review S1: a crash after any promotion step (simulated by the
// step hook) leaves a state the next start completes: the additional pair
// becomes the main pair with its fingerprint, and no additional file or
// marker remains.
func TestPromotionSurvivesACrashAtEveryStep(t *testing.T) {
	for _, step := range []string{"marker", "key", "cert", "removed"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			acmeDir, tlsDir := filepath.Join(dir, "acme"), filepath.Join(dir, "tls")
			if _, err := tlsacme.New(tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"203.0.113.7"}}); err != nil {
				t.Fatal(err)
			}
			cfg := tlsacme.Config{CacheDir: acmeDir, SelfSignedDir: tlsDir, Hosts: []string{"panel.example.net"}}
			m, err := tlsacme.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			extra := m.SelfSignedFingerprintFor("panel.example.net")
			for _, f := range []string{"self-signed.crt", "self-signed.key"} {
				if err := os.Remove(filepath.Join(tlsDir, f)); err != nil {
					t.Fatal(err)
				}
			}
			crash := errors.New("crash")
			restore := tlsacme.SetPromoteHook(func(s string) error {
				if s == step {
					return crash
				}
				return nil
			})
			_, err = tlsacme.New(cfg)
			restore()
			if !errors.Is(err, crash) {
				t.Fatalf("start with a crash at %s: %v", step, err)
			}
			again, err := tlsacme.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if again.Fingerprint() != extra || again.SelfSignedFingerprintFor("panel.example.net") != extra {
				t.Fatalf("main %s, want the promoted %s", again.Fingerprint(), extra)
			}
			for _, pattern := range []string{"self-signed-*", ".promote", "*.broken-*"} {
				if left, _ := filepath.Glob(filepath.Join(tlsDir, pattern)); len(left) != 0 {
					t.Fatalf("left %v", left)
				}
			}
		})
	}
}
