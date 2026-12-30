//go:build !halvo_e2e

package platform

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/runtime"
)

// scriptSystem records the calls and answers them by prefix: an output, or
// an error; every other call succeeds with no output.
type scriptSystem struct {
	calls []string
	out   map[string]string
	fail  map[string]error
}

func (s *scriptSystem) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := strings.Join(append([]string{name}, args...), " ")
	s.calls = append(s.calls, call)
	for prefix, err := range s.fail {
		if strings.HasPrefix(call, prefix) {
			return nil, err
		}
	}
	for prefix, out := range s.out {
		if strings.HasPrefix(call, prefix) {
			return []byte(out), nil
		}
	}
	switch {
	case strings.HasPrefix(call, "systemctl is-active"):
		return nil, exitStatus(3)
	case strings.HasPrefix(call, "nft list"):
		return nil, exitStatus(1) // no table
	}
	return nil, nil
}

func (s *scriptSystem) has(prefix string) bool {
	return slices.ContainsFunc(s.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// noContainers is a Docker host without Halvo containers.
type noContainers struct{ fakeContainers }

func (noContainers) List(context.Context) ([]runtime.Container, error)      { return nil, nil }
func (noContainers) ListTasks(context.Context) ([]runtime.TaskState, error) { return nil, nil }

func freeLock() (int, bool) { return 0, false }

// emptyHost is a node after a complete purge: the configured directories
// do not exist any more. It has no slices either, whatever the host of the test has.
func emptyHost(t *testing.T) UninstallOptions {
	t.Helper()
	c, base := purgeHost(t)
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	return UninstallOptions{Config: c, In: strings.NewReader(""), PanelInstalled: noPanel, Containers: &noContainers{}, CgroupRoot: t.TempDir(),
		EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "halvod-tls"), InstallLog: filepath.Join(base, "install.log"),
		DpkgLock: freeLock, Sleep: func(context.Context, time.Duration) {}}
}

// TASK-0420 AC-01..AC-03: only a known-absent package skips cleanup;
// partial purges and query failures still stop the unit and purge dpkg.
func TestUninstallPurgeRerunPackageState(t *testing.T) {
	const query = "dpkg-query --show --showformat=${db:Status-Abbrev} -- halvod"
	const nothingLeft = "nothing left to purge: no Halvo container, path, mount, Docker network, nftables table, slice or Halvo-labeled image remains\n"
	for _, tt := range []struct {
		name     string
		status   string
		queryErr error
		purgeErr error
		absent   bool
		code     int
	}{
		{name: "fully gone", queryErr: fmt.Errorf("dpkg-query: %w", exitStatus(1)), absent: true},
		{name: "not installed", status: "un ", absent: true},
		{name: "purged", status: "pn ", absent: true},
		{name: "package left", status: "ii "},
		{name: "half installed", status: "iU "},
		{name: "configuration left", status: "rc "},
		{name: "query error", queryErr: exitStatus(2), purgeErr: exitStatus(2), code: 1},
		{name: "query unavailable", queryErr: fmt.Errorf("dpkg-query not found"), purgeErr: exitStatus(2), code: 1},
		{name: "query canceled", queryErr: context.Canceled, purgeErr: context.Canceled, code: 1},
		{name: "empty status", purgeErr: exitStatus(2), code: 1},
		{name: "short status", status: "i", purgeErr: exitStatus(2), code: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := emptyHost(t)
			sys := &scriptSystem{
				out:  map[string]string{query: tt.status},
				fail: make(map[string]error),
			}
			if tt.queryErr != nil {
				sys.fail[query] = tt.queryErr
			}
			if tt.purgeErr != nil {
				sys.fail["dpkg --purge halvod"] = tt.purgeErr
			}
			var out bytes.Buffer
			o.System, o.Out = sys, &out
			(&fakeMounts{}).attach(&o)
			if code := Uninstall(t.Context(), o); code != tt.code {
				t.Fatalf("exit %d, want %d: %s", code, tt.code, out.String())
			}
			if !sys.has(query) {
				t.Fatalf("missing package query: %q", sys.calls)
			}
			if tt.absent {
				if out.String() != nothingLeft || sys.has("systemctl ") || sys.has("dpkg ") {
					t.Fatalf("output %q, calls %q", out.String(), sys.calls)
				}
				return
			}
			stop := slices.Index(sys.calls, "systemctl disable --now halvod.service")
			purge := slices.Index(sys.calls, "dpkg --purge halvod")
			if stop < 0 || purge <= stop || slices.Index(sys.calls, query) >= stop {
				t.Fatalf("cleanup missing or out of order: %q", sys.calls)
			}
			want := nothingLeft + "stop and disable halvod.service: done\n"
			if tt.purgeErr == nil {
				want += "purge the halvod package: done\n"
			} else {
				want += "purge the halvod package failed: " + tt.purgeErr.Error() + " \n"
			}
			if out.String() != want {
				t.Fatalf("output %q, want %q", out.String(), want)
			}
		})
	}
}

// TASK-0263 finding 2: a re-run after a complete or partial purge (the
// unit and the data already gone) exits 0, says nothing is left, needs no
// confirmation and still purges the package.
func TestUninstallPurgeRerunIsIdempotent(t *testing.T) {
	o := emptyHost(t)
	sys := &scriptSystem{
		fail: map[string]error{"systemctl disable": exitStatus(1)},
		out:  map[string]string{"dpkg-query ": "ii ", "systemctl show --property=LoadState": "not-found\n", "docker network ls": "bridge\nhost\nnone\n"},
	}
	var out bytes.Buffer
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), "nothing left to purge") || strings.Contains(out.String(), "Type ") || !strings.Contains(out.String(), "is not installed: nothing to stop") {
		t.Fatalf("output %s", out.String())
	}
	if !sys.has("dpkg --purge halvod") || sys.has("rm ") || sys.has("docker network rm") || sys.has("nft delete") {
		t.Fatalf("calls %q", sys.calls)
	}
	// A unit that exists but cannot be stopped is still a failure.
	sys = &scriptSystem{fail: map[string]error{"systemctl disable": exitStatus(1)}, out: map[string]string{"systemctl show": "loaded\n"}}
	out.Reset()
	o = emptyHost(t)
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "stop and disable halvod.service failed") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	// The plain uninstall is idempotent too.
	sys = &scriptSystem{fail: map[string]error{"systemctl disable": exitStatus(1)}, out: map[string]string{"systemctl show": "not-found\n"}}
	out.Reset()
	o = emptyHost(t)
	o.Config.Purge = false
	o.System, o.Out = sys, &out
	if code := Uninstall(t.Context(), o); code != 0 || !sys.has("dpkg --remove halvod") {
		t.Fatalf("exit %d, calls %q: %s", code, sys.calls, out.String())
	}
}

// TASK-0263 finding 3: dpkg runs only once no other package manager holds
// the lock, waiting a bounded time; a lock that stays fails with
// dpkg_locked without running dpkg.
func TestUninstallWaitsForTheDpkgLock(t *testing.T) {
	for _, purge := range []bool{false, true} {
		o := emptyHost(t)
		o.Config.Purge = purge
		checks := 0
		var slept time.Duration
		o.DpkgLock = func() (int, bool) { checks++; return 4242, checks <= 3 }
		o.Sleep = func(_ context.Context, d time.Duration) { slept += d }
		sys := &scriptSystem{}
		var out bytes.Buffer
		o.System, o.Out = sys, &out
		(&fakeMounts{}).attach(&o)
		if code := Uninstall(t.Context(), o); code != 0 || slept != 3*dpkgLockPoll || !strings.Contains(out.String(), "pid 4242") {
			t.Fatalf("purge=%v: exit %d, slept %s: %s", purge, code, slept, out.String())
		}
		if n := len(slices.DeleteFunc(slices.Clone(sys.calls), func(c string) bool { return !strings.HasPrefix(c, "dpkg ") })); n != 1 {
			t.Fatalf("purge=%v: dpkg ran %d times: %q", purge, n, sys.calls)
		}

		o = emptyHost(t)
		o.Config.Purge = purge
		slept = 0
		o.DpkgLock = func() (int, bool) { return 4242, true }
		o.Sleep = func(_ context.Context, d time.Duration) { slept += d }
		o.LockWait = time.Minute
		sys = &scriptSystem{}
		out.Reset()
		o.System, o.Out = sys, &out
		(&fakeMounts{}).attach(&o)
		if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "(dpkg_locked)") || slept != time.Minute {
			t.Fatalf("purge=%v: exit %d, slept %s: %s", purge, code, slept, out.String())
		}
		if sys.has("dpkg ") {
			t.Fatalf("purge=%v: dpkg ran while locked: %q", purge, sys.calls)
		}
	}
	// dpkg that lost the race for the lock is run again once it is free.
	o := emptyHost(t)
	checks := 0
	o.DpkgLock = func() (int, bool) { checks++; return 7, checks == 2 }
	runs := 0
	sys := &raceSystem{scriptSystem: scriptSystem{}, runs: &runs}
	var out bytes.Buffer
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 || runs != 2 {
		t.Fatalf("exit %d, dpkg runs %d: %s", code, runs, out.String())
	}
}

// raceSystem fails the first dpkg run as if another process had taken the
// lock just before it.
type raceSystem struct {
	scriptSystem
	runs *int
}

func (r *raceSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "dpkg" {
		*r.runs++
		if *r.runs == 1 {
			_, _ = r.scriptSystem.Run(ctx, name, args...)
			return []byte("dpkg: error: dpkg frontend lock was locked"), exitStatus(2)
		}
	}
	return r.scriptSystem.Run(ctx, name, args...)
}

// TASK-0263 finding 5: --purge removes the daemon's Docker networks (the
// bridge halvo0 goes with them) and its nftables table after the
// containers, and deletes the pinned panel certificate and node.sh's log;
// networks of others stay.
func TestUninstallPurgeRemovesNetworksAndLeftovers(t *testing.T) {
	c, base := purgeHost(t)
	pem := filepath.Join(c.StateDir, "panel.pem")
	log := filepath.Join(base, "halvo-node-install.log")
	for _, f := range []string{pem, log} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var order []string
	containers := &fakeContainers{log: &order}
	sys := &scriptSystem{out: map[string]string{"docker network ls": "bridge\nhalvo\nhalvo-macvlan\nhalvo-other\n", "nft list tables": "table inet halvo\ntable inet halvo_other\n"}}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: containers, PanelInstalled: noPanel,
		EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: log, DpkgLock: freeLock}
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	want := []string{"docker network rm -- halvo", "docker network rm -- halvo-macvlan", "nft delete table inet halvo"}
	var got []string
	for _, call := range sys.calls {
		if strings.HasPrefix(call, "docker network rm") || strings.HasPrefix(call, "nft delete") {
			got = append(got, call)
		}
	}
	if !slices.Equal(got, want) || len(order) != 3 {
		t.Fatalf("network calls %q (want %q), containers %v", got, want, order)
	}
	if first := slices.Index(sys.calls, want[0]); first < slices.IndexFunc(sys.calls, func(c string) bool { return strings.HasPrefix(c, "systemctl is-active") }) ||
		first > slices.Index(sys.calls, "dpkg --purge halvod") {
		t.Fatalf("networks removed out of order: %q", sys.calls)
	}
	for _, p := range []string{pem, log} {
		if !sys.has("rm -rf --one-file-system -- " + p) {
			t.Fatalf("%s not deleted: %q", p, sys.calls)
		}
	}
	if !strings.Contains(out.String(), "the Docker networks halvo, halvo-macvlan (with the bridge halvo0), the nftables tables inet halvo, netdev halvo_macvlan, inet halvo_host and inet halvo_host_<server>, the slices halvo-host-<server>.slice and halvod's own images (label halvo.netns_holder.sha256)") {
		t.Fatalf("output %s", out.String())
	}
	// A leftover network alone is not "nothing left": it asks first.
	o = emptyHost(t)
	sys = &scriptSystem{out: map[string]string{"docker network ls": "halvo\n"}}
	out.Reset()
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "aborted") || sys.has("docker network rm") {
		t.Fatalf("exit %d: %s", code, out.String())
	}
}

func TestUninstallDockerMarkers(t *testing.T) {
	for _, mode := range []string{"uninstall", "purge"} {
		t.Run(mode, func(t *testing.T) {
			c, base := purgeHost(t)
			var paths []string
			for _, name := range []string{".docker-installed-by-halvo", ".docker-configured-by-halvo"} {
				path := filepath.Join(c.StateDir, name)
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, path)
			}
			sys := &scriptSystem{}
			var out bytes.Buffer
			o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys,
				Containers: &noContainers{}, PanelInstalled: noPanel, DpkgLock: freeLock,
				EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: filepath.Join(base, "install.log")}
			(&fakeMounts{}).attach(&o)
			if mode == "uninstall" {
				o.Config.Purge = false
			}
			if rc := Uninstall(t.Context(), o); rc != 0 {
				t.Fatalf("exit %d: %s", rc, out.String())
			}
			for _, path := range paths {
				if got := sys.has("rm -rf --one-file-system -- " + path); got != o.Config.Purge {
					t.Errorf("remove %q = %t, calls: %q", path, got, sys.calls)
				}
			}
		})
	}
}

// TASK-0283 (TASK-0271 finding 2): --purge removes only images with
// halvod's own label (the netns holders): the listing is filtered by that
// label, a tagged image goes by its reference and an untagged one by its
// ID. Egg images carry no Halvo label and are never listed or removed. A
// labeled image alone is a leftover, so a re-run does not skip it.
func TestUninstallPurgeRemovesOnlyHalvoLabeledImages(t *testing.T) {
	const ls = "docker image ls --filter label=halvo.netns_holder.sha256 --format {{.Repository}}:{{.Tag}} {{.ID}}"
	o := emptyHost(t)
	o.In = strings.NewReader("purge\n")
	sys := &scriptSystem{out: map[string]string{ls: "halvo/netns-holder:0.90.1 3f2a\nhalvo/netns-holder:0.90.0 9b1c\n<none>:<none> 77de\n"}}
	var out bytes.Buffer
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	var got []string
	for _, call := range sys.calls {
		if strings.HasPrefix(call, "docker image") && call != ls {
			got = append(got, call)
		}
	}
	want := []string{"docker image rm -- halvo/netns-holder:0.90.1", "docker image rm -- halvo/netns-holder:0.90.0", "docker image rm -- 77de"}
	if !slices.Equal(got, want) || strings.Contains(out.String(), "nothing left to purge") {
		t.Fatalf("image calls %q (want %q): %s", got, want, out.String())
	}
	if !slices.ContainsFunc(sys.calls, func(c string) bool { return c == ls }) {
		t.Fatalf("images not listed by the label: %q", sys.calls)
	}
	// No labeled image (only egg images on the host): nothing to remove.
	o = emptyHost(t)
	sys = &scriptSystem{}
	out.Reset()
	o.System, o.Out = sys, &out
	(&fakeMounts{}).attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 || sys.has("docker image rm") || !strings.Contains(out.String(), "nothing left to purge") {
		t.Fatalf("exit %d, calls %q: %s", code, sys.calls, out.String())
	}
}

// TASK-0263: the lock holder comes from /proc/locks by the lock files'
// inode numbers; a blocked waiter holds nothing.
func TestDpkgLockHolder(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "lock-frontend")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no inode numbers")
	}
	table := filepath.Join(dir, "locks")
	write := func(content string) {
		if err := os.WriteFile(table, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(fmt.Sprintf("1: POSIX  ADVISORY  WRITE 999 08:01:%d 0 EOF\n1: -> POSIX  ADVISORY  WRITE 1000 08:01:%d 0 EOF\n", st.Ino+1, st.Ino))
	if pid, held := dpkgLockHolder(table, []string{lock, filepath.Join(dir, "missing")}); held {
		t.Fatalf("held by %d", pid)
	}
	write(fmt.Sprintf("1: POSIX  ADVISORY  WRITE 999 08:01:%d 0 EOF\n2: POSIX  ADVISORY  WRITE 74031 08:01:%d 0 EOF\n", st.Ino+1, st.Ino))
	if pid, held := dpkgLockHolder(table, []string{lock}); !held || pid != 74031 {
		t.Fatalf("holder %d %v", pid, held)
	}
	if _, held := dpkgLockHolder(filepath.Join(dir, "none"), []string{lock}); held {
		t.Fatal("no lock table, still held")
	}
}
