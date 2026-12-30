//go:build linux || darwin

package sftp

import (
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/halvo/halvo/internal/daemon/fs"
)

// openSSH runs the programs of the installed OpenSSH against the server.
type openSSH struct {
	h    *harness
	opts []string
	src  string // local files
}

func newOpenSSH(t *testing.T, h *harness) *openSSH {
	t.Helper()
	for _, name := range []string{"ssh", "scp", "sftp"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip("needs ssh, scp and sftp of OpenSSH; the other tests of this file pin the requests")
		}
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	must(t, err)
	sshPub, err := ssh.NewPublicKey(pub)
	must(t, err)
	h.panel.addKey("alice", sshPub)
	block, err := ssh.MarshalPrivateKey(priv, "")
	must(t, err)
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	must(t, os.WriteFile(key, pem.EncodeToMemory(block), 0o600))
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- h.srv.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); must(t, <-served) })
	_, port, err := net.SplitHostPort(ln.Addr().String())
	must(t, err)
	o := &openSSH{h: h, src: filepath.Join(dir, "src")}
	must(t, os.Mkdir(o.src, 0o750))
	for _, v := range []string{"StrictHostKeyChecking=no", "UserKnownHostsFile=/dev/null", "IdentitiesOnly=yes", "BatchMode=yes", "LogLevel=ERROR"} {
		o.opts = append(o.opts, "-o", v)
	}
	o.opts = append(o.opts, "-F", "/dev/null", "-i", key, "-P", port)
	return o
}

func (o *openSSH) put(name, content string, mode os.FileMode) string {
	o.h.t.Helper()
	p := filepath.Join(o.src, name)
	must(o.h.t, os.MkdirAll(filepath.Dir(p), 0o750))
	must(o.h.t, os.WriteFile(p, []byte(content), 0o600))
	must(o.h.t, os.Chmod(p, mode))
	must(o.h.t, os.Chtimes(p, oldATime, oldMTime))
	return p
}

// run returns the output and the exit status of one command.
func (o *openSSH) run(stdin, name string, args ...string) (string, int) {
	o.h.t.Helper()
	ctx, cancel := context.WithTimeout(o.h.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, append(append([]string{}, o.opts...), args...)...) //nolint:gosec // fixed program names of the test
	cmd.Stdin = strings.NewReader(stdin)
	out, _ := cmd.CombinedOutput() // the status says it
	return string(out), cmd.ProcessState.ExitCode()
}

func (o *openSSH) scp(args ...string) (string, int) {
	o.h.t.Helper()
	args[len(args)-1] = o.h.username() + "@127.0.0.1:" + args[len(args)-1]
	return o.run("", "scp", args...)
}

func (o *openSSH) wantOK(what, out string, code int) {
	o.h.t.Helper()
	if code != 0 || strings.TrimSpace(out) != "" {
		o.h.t.Fatalf("%s: exit %d\n%s", what, code, out)
	}
}

// TestOpenSSHUploads: scp and sftp of the installed OpenSSH upload new and
// existing files, end with exit status 0 and leave nothing behind.
// AC: SPEC-0003 AC-52
// Task: TASK-0683 AC-01, AC-02, AC-03
func TestOpenSSHUploads(t *testing.T) {
	h := newHarness(t, 0)
	o := newOpenSSH(t, h)
	small, big := "short\n", strings.Repeat("0123456789abcdef", 100_000) // 1.6 MB: many writes at once
	for name, tt := range map[string]struct{ before, content string }{
		"new file":           {"", big},
		"longer over short":  {small, big},
		"shorter over long":  {big, small},
		"short over a chunk": {strings.Repeat("x", 32<<10), big},
		"same size":          {strings.Repeat("y", len(big)), big},
		"empty over long":    {big, ""},
		"over an empty file": {"\x00empty", big},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(h.dir, "f.bin"))
			switch tt.before {
			case "":
			case "\x00empty":
				h.put("f.bin", "")
			default:
				h.put("f.bin", tt.before)
			}
			out, code := o.scp(o.put("f.bin", tt.content, 0o640), "/f.bin")
			o.wantOK("scp", out, code)
			if h.read("f.bin") != tt.content {
				t.Fatalf("%d bytes, want %d (or other content)", len(h.read("f.bin")), len(tt.content))
			}
		})
	}

	out, code := o.scp("-p", o.put("p.bin", small, 0o604), "/f.bin")
	o.wantOK("scp -p over a file", out, code)
	h.wantMode("f.bin", 0o604)
	h.wantTimes("f.bin", oldATime, oldMTime)

	o.put("tree/sub/one", "1", 0o600)
	o.put("tree/two", big, 0o600)
	for _, what := range []string{"scp -r", "scp -r again"} {
		out, code = o.scp("-r", filepath.Join(o.src, "tree"), "/")
		o.wantOK(what, out, code)
	}
	if h.read("tree/sub/one") != "1" || h.read("tree/two") != big {
		t.Fatal("tree differs")
	}

	h.put("part.bin", big[:40_000])
	batch := "put " + o.put("s.bin", big, 0o600) + " /s.bin\nput " + filepath.Join(o.src, "s.bin") + " /s.bin\nreput " + filepath.Join(o.src, "s.bin") + " /part.bin\nput -p " + o.put("kept.bin", small, 0o600) + " /kept.bin\n"
	out, code = o.run(batch, "sftp", "-q", "-b", "-", h.username()+"@127.0.0.1")
	if code != 0 {
		t.Fatalf("sftp: exit %d\n%s", code, out)
	}
	if h.read("s.bin") != big || h.read("part.bin") != big {
		t.Fatal("sftp put or reput differs")
	}
	h.wantTimes("kept.bin", oldATime, oldMTime)
	h.settled()
}

// TestAttackOpenSSHUploadRefused: a denied path and a file over the quota
// fail with an exit status other than 0 and change nothing.
// Task: TASK-0683 AC-03 (S-06)
func TestAttackOpenSSHUploadRefused(t *testing.T) {
	h := newHarness(t, 256<<10)
	o := newOpenSSH(t, h)
	list, err := fs.CompileDenylist([]string{"secret.yml"})
	must(t, err)
	h.deny.Set(list)
	h.put("secret.yml", "secret")
	h.put("f.bin", "content")
	for name, tt := range map[string]struct{ path, size, msg string }{
		"denied":              {"/secret.yml", "small", "denied"},
		"over the quota":      {"/f.bin", strings.Repeat("x", 300<<10), "unknown status"}, // OpenSSH has no text for status 15
		"over the quota, new": {"/new.bin", strings.Repeat("x", 300<<10), "unknown status"},
	} {
		out, code := o.scp(o.put("up", tt.size, 0o600), tt.path)
		if code == 0 || !strings.Contains(strings.ToLower(out), tt.msg) {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
	if h.read("secret.yml") != "secret" || h.read("f.bin") != "content" {
		t.Fatal("changed by a refused upload")
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "new.bin")); !os.IsNotExist(err) {
		t.Fatal("published over the quota")
	}
	h.settled()
}

// settled waits for the end of every session and checks that nothing is left.
func (h *harness) settled() {
	h.t.Helper()
	waitFor(h.t, func() bool { return h.sessions() == 0 && h.authz.count() == 0 })
	h.wantClean()
}
