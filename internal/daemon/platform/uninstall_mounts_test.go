//go:build !halvo_e2e

package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeMounts is a mount table: Unmount removes the topmost mount at a path,
// as umount(2) does, and records the call in a shared log.
type fakeMounts struct {
	points []string
	log    *[]string
	// fail maps a mount point to the error its unmount returns.
	fail map[string]error
	// gone are mount points that vanish on their own before the unmount
	// (another process unmounted them): the unmount fails EINVAL.
	gone map[string]bool
	// canonical maps a mount point to what EvalSymlinks resolves it to.
	canonical map[string]string
	reads     int
}

func (f *fakeMounts) attach(o *UninstallOptions) {
	o.Mountinfo = f.mountinfo
	o.Unmount = f.unmount
	o.EvalSymlinks = func(p string) (string, error) {
		if r, ok := f.canonical[p]; ok {
			return r, nil
		}
		return p, nil
	}
}

func (f *fakeMounts) mountinfo() (io.ReadCloser, error) {
	f.reads++
	var b strings.Builder
	b.WriteString("22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n")
	for i, p := range f.points {
		fmt.Fprintf(&b, "%d 22 8:1 /x %s rw,nosuid,nodev,relatime shared:1 - ext4 /dev/sda1 rw\n", 100+i, strings.ReplaceAll(p, " ", `\040`))
	}
	return io.NopCloser(strings.NewReader(b.String())), nil
}

func (f *fakeMounts) unmount(p string) error {
	if f.log != nil {
		*f.log = append(*f.log, "unmount "+p)
	}
	if err := f.fail[p]; err != nil {
		return err
	}
	if f.gone[p] {
		f.points = slices.DeleteFunc(f.points, func(q string) bool { return q == p })
		return errors.New("invalid argument")
	}
	for i := len(f.points) - 1; i >= 0; i-- {
		if f.points[i] == p {
			f.points = slices.Delete(f.points, i, i+1)
			return nil
		}
	}
	return errors.New("invalid argument")
}

// loggedContainers records removals in the shared log.
func loggedContainers(log *[]string) *fakeContainers { return &fakeContainers{log: log} }

// loggedSystem records package and delete calls in the shared log.
type loggedSystem struct {
	recordSystem
	log *[]string
}

func (l *loggedSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := l.recordSystem.Run(ctx, name, args...)
	if name == "dpkg" || name == "rm" {
		*l.log = append(*l.log, name+" "+args[len(args)-1])
	}
	return out, err
}

// realBase resolves the temp dir like the kernel lists it (macOS /var is a
// symlink to /private/var).
func realBase(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TASK-0257 AC-01, AC-02, AC-03: --purge unmounts the per-server quota
// bind mounts (and stacked or nested mounts and staging mounts) after the
// containers are gone and before the package and the data, deepest first,
// and nothing outside the deleted paths and the staging directory.
func TestUninstallPurgeUnmountsBelowDataFirst(t *testing.T) {
	c, base := purgeHost(t)
	rb := realBase(t, base)
	servers, state, staging := filepath.Join(rb, "servers"), filepath.Join(rb, "state"), filepath.Join(rb, "staging")
	var log []string
	mounts := &fakeMounts{log: &log, points: []string{
		servers,                          // a dedicated disk for the servers directory: kept
		servers + "/srv_a",               // quota self bind
		servers + "/srv_a",               // stacked on it
		servers + "/srv_b",               // quota self bind
		servers + "/srv_b/data/tmp",      // nested below it
		servers + "/srv c",               // escaped in mountinfo
		servers + "2/srv_x",              // a sibling directory that only shares the name prefix
		state + "/foreign",               // the state directory itself is not deleted
		state,                            // nor its mount
		staging + "/srv_a/m1",            // a staging mount
		"/srv/admin",                     // an admin mount source
		filepath.Join(rb, "other/mount"), // unrelated
	}}
	sys := &loggedSystem{log: &log}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: loggedContainers(&log), PanelInstalled: noPanel,
		EnvFile: filepath.Join(base, "missing.env"), TLSDir: filepath.Join(base, "missing-tls")}
	mounts.attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	var unmounts []string
	for _, l := range log {
		if p, ok := strings.CutPrefix(l, "unmount "); ok {
			unmounts = append(unmounts, p)
		}
	}
	want := []string{servers + "/srv_b/data/tmp", staging + "/srv_a/m1", servers + "/srv c", servers + "/srv_a", servers + "/srv_a", servers + "/srv_b"}
	if !slices.Equal(unmounts, want) {
		t.Fatalf("unmounts %q\nwant %q", unmounts, want)
	}
	// Containers, then every unmount, then the package and the data.
	lastRemove := slices.IndexFunc(log, func(l string) bool { return strings.HasPrefix(l, "unmount ") }) - 1
	firstAfter := slices.IndexFunc(log, func(l string) bool { return strings.HasPrefix(l, "dpkg ") || strings.HasPrefix(l, "rm ") })
	lastUnmount := 0
	for i, l := range log {
		if strings.HasPrefix(l, "unmount ") {
			lastUnmount = i
		}
	}
	if lastRemove < 0 || log[lastRemove] != "remove t1" || firstAfter < lastUnmount {
		t.Fatalf("order %q", log)
	}
	// Prefix confinement: these stay mounted.
	kept := []string{servers, servers + "2/srv_x", state + "/foreign", state, "/srv/admin", filepath.Join(rb, "other/mount")}
	if !slices.Equal(mounts.points, kept) {
		t.Fatalf("left %q\nwant %q", mounts.points, kept)
	}
	// The planned unmounts are listed before the prompt.
	prompt := strings.Index(out.String(), "Type \"purge\"")
	for _, p := range want {
		if i := strings.Index(out.String(), "    "+p+"\n"); i < 0 || i > prompt {
			t.Fatalf("%s not listed before the prompt:\n%s", p, out.String())
		}
	}
}

// AC-03 idempotence: a second purge with nothing left mounted unmounts
// nothing, and a mount that disappears between the read and the unmount is
// not a failure.
func TestUninstallPurgeUnmountIdempotent(t *testing.T) {
	c, base := purgeHost(t)
	servers := filepath.Join(realBase(t, base), "servers")
	mounts := &fakeMounts{points: []string{servers + "/srv_a", servers + "/srv_b"}, gone: map[string]bool{servers + "/srv_a": true}}
	for run := range 2 {
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: &recordSystem{}, Containers: &fakeContainers{}, PanelInstalled: noPanel,
			EnvFile: filepath.Join(base, "missing.env"), TLSDir: filepath.Join(base, "missing-tls")}
		mounts.attach(&o)
		if code := Uninstall(t.Context(), o); code != 0 {
			t.Fatalf("run %d: exit %d: %s", run, code, out.String())
		}
		if len(mounts.points) != 0 {
			t.Fatalf("run %d: left %q", run, mounts.points)
		}
		if run == 1 && strings.Contains(out.String(), "unmount") {
			t.Fatalf("second run unmounted something:\n%s", out.String())
		}
	}
}

// AC-02: an unmount that keeps failing aborts before the package and the
// data, naming the mount point and the cause; so does a mount point whose
// path now resolves elsewhere (a symlink swapped in), which is never
// unmounted.
func TestUninstallPurgeUnmountFailureNamesTheMount(t *testing.T) {
	c, base := purgeHost(t)
	servers := filepath.Join(realBase(t, base), "servers")
	for name, m := range map[string]*fakeMounts{
		"busy":    {points: []string{servers + "/srv_a", servers + "/srv_b"}, fail: map[string]error{servers + "/srv_b": errors.New("operation not permitted")}},
		"symlink": {points: []string{servers + "/srv_a", servers + "/srv_b"}, canonical: map[string]string{servers + "/srv_b": "/etc"}},
	} {
		var log []string
		m.log = &log
		sys := &recordSystem{}
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: &fakeContainers{}, PanelInstalled: noPanel,
			EnvFile: filepath.Join(base, "missing.env"), TLSDir: filepath.Join(base, "missing-tls")}
		m.attach(&o)
		if code := Uninstall(t.Context(), o); code != 1 {
			t.Fatalf("%s: exit %d: %s", name, code, out.String())
		}
		for _, call := range sys.calls {
			if strings.HasPrefix(call, "dpkg") || strings.HasPrefix(call, "rm") {
				t.Fatalf("%s: %q after a failed unmount", name, call)
			}
		}
		if !strings.Contains(out.String(), "unmount failed: "+servers+"/srv_b: ") || !strings.Contains(out.String(), "no data was deleted") {
			t.Fatalf("%s: output %s", name, out.String())
		}
		if name == "symlink" && slices.Contains(log, "unmount "+servers+"/srv_b") {
			t.Fatalf("unmounted a path that resolves elsewhere: %q", log)
		}
		if !slices.Equal(m.points, []string{servers + "/srv_b"}) {
			t.Fatalf("%s: left %q", name, m.points)
		}
	}
}

// AC-02: an unreadable mount table refuses before anything changes.
func TestUninstallPurgeRefusesWithoutMountTable(t *testing.T) {
	c, base := purgeHost(t)
	sys := &recordSystem{}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: &fakeContainers{}, PanelInstalled: noPanel,
		EnvFile: filepath.Join(base, "missing.env"), TLSDir: filepath.Join(base, "missing-tls"),
		Mountinfo: func() (io.ReadCloser, error) { return nil, os.ErrPermission }}
	if code := Uninstall(t.Context(), o); code != 1 || len(sys.calls) != 0 || !strings.Contains(out.String(), "reading the mount table failed") {
		t.Fatalf("exit %d, calls %q: %s", code, sys.calls, out.String())
	}
}

// AC-02: uninstall without --purge keeps the data and its mounts.
func TestUninstallKeepsMounts(t *testing.T) {
	c, base := purgeHost(t)
	c.Purge = false
	servers := filepath.Join(realBase(t, base), "servers")
	var log []string
	mounts := &fakeMounts{log: &log, points: []string{servers + "/srv_a"}}
	var out bytes.Buffer
	o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader(""), Out: &out, System: &recordSystem{}}
	mounts.attach(&o)
	if code := Uninstall(t.Context(), o); code != 0 || len(log) != 0 || mounts.reads != 0 {
		t.Fatalf("exit %d, unmounts %q, reads %d: %s", code, log, mounts.reads, out.String())
	}
}

// The prefixes are the deleted paths and the staging directory, resolved;
// a missing path and the root are never a prefix.
func TestPurgeMountPrefixes(t *testing.T) {
	base := realBase(t, t.TempDir())
	link := filepath.Join(base, "link")
	if err := os.Mkdir(filepath.Join(base, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "data"), link); err != nil {
		t.Fatal(err)
	}
	got := purgeMountPrefixes([]string{link, filepath.Join(base, "missing"), "/", filepath.Join(base, "data")}, "")
	if !slices.Equal(got, []string{filepath.Join(base, "data")}) {
		t.Fatalf("prefixes %q", got)
	}
}
