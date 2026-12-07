package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/daemon/connlimit"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// SPEC-0014 AC-12, D6: --log-file rotates by size; at most count files
// remain, the oldest is dropped, no record is split and no file exceeds the
// bound (a record is never larger than the bound here).
// AC: SPEC-0014 AC-12
func TestRotatingFileRotatesBySize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "halvod.log")
	r, err := openRotatingFile(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	record := []byte(strings.Repeat("x", 39) + "\n") // 40 bytes: two per file
	for i := range 9 {
		record[0] = byte('a' + i)
		if n, err := r.Write(record); err != nil || n != len(record) {
			t.Fatal(n, err)
		}
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	// a b | c d | e f | g h | i  →  .2 = e f, .1 = g h, active = i.
	for name, first := range map[string]string{"halvod.log": "i", "halvod.log.1": "gh", "halvod.log.2": "ef"} {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), name)) //nolint:gosec // test: the rotator's own files
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > 100 || len(b) != 40*len(first) {
			t.Fatalf("%s: %d bytes", name, len(b))
		}
		for i, c := range first {
			if string(b[i*40]) != string(c) || b[i*40+39] != '\n' {
				t.Fatalf("%s: %q", name, b)
			}
		}
		info, _ := os.Stat(filepath.Join(filepath.Dir(path), name))
		if info.Mode().Perm() != 0600 {
			t.Fatalf("%s mode %v", name, info.Mode())
		}
	}
	if _, err = os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatal("more than count files kept", err)
	}
	// Reopening appends and counts the existing size.
	r, err = openRotatingFile(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = r.Write(record)
	_, _ = r.Write(record) // 3 × 40 > 100: rotates
	_ = r.Close()
	if b, _ := os.ReadFile(path + ".1"); len(b) != 80 { //nolint:gosec // test: the rotator's own files
		t.Fatalf("append after reopen: %q", b)
	}
	if _, err = r.Write(record); err == nil {
		t.Fatal("write after close accepted")
	}
}

// The log file is never opened through a symlink, never a non-file.
func TestRotatingFileRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "halvod.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRotatingFile(link); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := OpenRotatingFile(dir); err == nil {
		t.Fatal("directory accepted")
	}
	if _, err := openRotatingFile(filepath.Join(dir, "x"), 0, 1); err == nil {
		t.Fatal("zero bound accepted")
	}
}

// D6: standard error (journald) by default, the file with --log-file;
// --log-level changes only the verbosity.
func TestConfigureLogger(t *testing.T) {
	var stderr bytes.Buffer
	logger, closer, err := ConfigureLogger(&stderr, "", slog.LevelWarn)
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("hidden")
	logger.Warn("shown", "k", "v")
	_ = closer.Close()
	if strings.Contains(stderr.String(), "hidden") || !strings.Contains(stderr.String(), `"msg":"shown","k":"v"`) {
		t.Fatalf("stderr %q", stderr.String())
	}
	path := filepath.Join(t.TempDir(), "halvod.log")
	logger, closer, err = ConfigureLogger(&stderr, path, slog.LevelDebug)
	if err != nil {
		t.Fatal(err)
	}
	logger.Debug("debug record")
	if err = closer.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path) //nolint:gosec // test: the rotator's own files
	var record map[string]any
	if err = json.Unmarshal(b, &record); err != nil || record["msg"] != "debug record" || record["level"] != "DEBUG" {
		t.Fatalf("file %q: %v", b, err)
	}
	if _, _, err = ConfigureLogger(&stderr, filepath.Join(t.TempDir(), "missing", "x.log"), slog.LevelInfo); err == nil {
		t.Fatal("unopenable log file accepted")
	}
}

func zoneFiles(t *testing.T, timezone string, localtime string) {
	t.Helper()
	dir := t.TempDir()
	saved := hostZoneFiles
	t.Cleanup(func() { hostZoneFiles = saved })
	hostZoneFiles.timezone, hostZoneFiles.localtime = filepath.Join(dir, "timezone"), filepath.Join(dir, "localtime")
	if timezone != "" {
		if err := os.WriteFile(hostZoneFiles.timezone, []byte(timezone), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if localtime != "" {
		if err := os.Symlink(localtime, hostZoneFiles.localtime); err != nil {
			t.Fatal(err)
		}
	}
}

// SPEC-0014 AC-12, D8: the flag, then /etc/timezone, then the
// /etc/localtime link; validated with time.LoadLocation, never rewritten;
// invalid or undeterminable is UTC with a warning.
// AC: SPEC-0014 AC-12
func TestResolveTimezone(t *testing.T) {
	for _, tc := range []struct {
		name, flag, timezone, localtime string
		want, source                    string
		warn                            bool
	}{
		{name: "flag", flag: "America/Argentina/Buenos_Aires", timezone: "Europe/Berlin\n", want: "America/Argentina/Buenos_Aires", source: "flag"},
		{name: "flag with plus", flag: "Etc/GMT+5", want: "Etc/GMT+5", source: "flag"},
		{name: "invalid flag", flag: "Mars/Olympus_Mons", timezone: "Europe/Berlin\n", want: "UTC", source: "flag", warn: true},
		{name: "path flag", flag: "../../etc/passwd", want: "UTC", source: "flag", warn: true},
		{name: "space flag", flag: "Europe/Berlin ", want: "UTC", source: "flag", warn: true},
		{name: "Local", flag: "Local", want: "UTC", source: "flag", warn: true},
		{name: "etc timezone", timezone: "Europe/Berlin\n", localtime: "/usr/share/zoneinfo/Asia/Tokyo", want: "Europe/Berlin", source: "/etc/timezone"},
		{name: "etc timezone crlf", timezone: "Europe/Berlin\r\n", want: "Europe/Berlin", source: "/etc/timezone"},
		{name: "invalid etc timezone", timezone: "Not/A_Zone\n", localtime: "/usr/share/zoneinfo/Asia/Tokyo", want: "UTC", source: "/etc/timezone", warn: true},
		{name: "localtime", localtime: "/usr/share/zoneinfo/Asia/Tokyo", want: "Asia/Tokyo", source: "/etc/localtime"},
		{name: "relative localtime", localtime: "../usr/share/zoneinfo/America/New_York", want: "America/New_York", source: "/etc/localtime"},
		{name: "localtime elsewhere", localtime: "/opt/zone", want: "UTC", source: "/etc/localtime", warn: true},
		{name: "nothing", want: "UTC", source: "default", warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			zoneFiles(t, tc.timezone, tc.localtime)
			got := ResolveTimezone(tc.flag)
			if got.Name != tc.want || got.Source != tc.source || (got.Warning != "") != tc.warn {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// SPEC-0014 AC-12, D9: directory checks fail closed on world-writable
// directories and foreign owners, warn on group-writable ones; SPEC-0012
// D53 refuses a group-writable --state-dir or --servers-dir too.
// AC: SPEC-0014 AC-12
func TestCheckDirs(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, mode os.FileMode) string {
		p := filepath.Join(root, name)
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok, world, sticky, group := mk("ok", 0700), mk("world", 0777), mk("sticky", 0o1777), mk("group", 0770)
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := checkDirs([][2]string{{"--state-dir", ok}, {"--servers-dir", filepath.Join(root, "missing")}}); len(got) != 0 {
		t.Fatalf("clean: %v", got)
	}
	for dir, fatal := range map[string]bool{world: true, sticky: true, file: true, group: false} {
		got := checkDirs([][2]string{{"--backups-dir", dir}})
		if len(got) != 1 || got[0].Fatal != fatal || got[0].Flag != "--backups-dir" || got[0].Dir != dir {
			t.Fatalf("%s: %v", dir, got)
		}
	}
	for _, flag := range []string{"--state-dir", "--servers-dir"} {
		for _, dir := range []string{world, sticky, file, group} {
			got := checkDirs([][2]string{{flag, dir}})
			if len(got) != 1 || !got[0].Fatal || got[0].Flag != flag || got[0].Dir != dir {
				t.Fatalf("%s %s: %v", flag, dir, got)
			}
		}
		// D53: a missing directory's parent is checked and named.
		got := checkDirs([][2]string{{flag, filepath.Join(group, "a", "b")}})
		if len(got) != 1 || !got[0].Fatal || got[0].Dir != group || !strings.Contains(got[0].Problem, "group-writable") {
			t.Fatalf("%s parent: %v", flag, got)
		}
	}
	if got := checkDirs([][2]string{{"--backups-dir", filepath.Join(world, "missing")}, {"--state-dir", ""}}); len(got) != 0 {
		t.Fatalf("a missing backups directory and an unset flag are not checked: %v", got)
	}
	saved := euid
	t.Cleanup(func() { euid = saved })
	if os.Geteuid() != 0 {
		euid = func() int { return 4242 }
		if got := checkDirs([][2]string{{"--backups-dir", ok}}); len(got) != 1 || !got[0].Fatal || !strings.Contains(got[0].Problem, "owned by another user") {
			t.Fatalf("foreign owner: %v", got)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(ok, link); err != nil {
			t.Fatal(err)
		}
		if got := checkDirs([][2]string{{"--state-dir", link}}); len(got) != 1 || !got[0].Fatal || !strings.Contains(got[0].Problem, "symlink") {
			t.Fatalf("foreign symlink: %v", got)
		}
	}
}

// A world-writable --servers-dir stops halvod run before anything else.
func TestRunRefusesUnsafeDirectories(t *testing.T) {
	state := t.TempDir()
	servers := filepath.Join(t.TempDir(), "servers")
	if err := os.Mkdir(servers, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(servers, 0777); err != nil { //nolint:gosec // test: an unsafe directory
		t.Fatal(err)
	}
	c, err := config.Parse([]string{"run", "--dev", "--listen", "127.0.0.1:0", "--state-dir", state, "--servers-dir", servers, "--backups-dir", filepath.Join(state, "backups")})
	if err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), c)
	if err == nil || !strings.Contains(err.Error(), "--servers-dir") || !strings.Contains(err.Error(), "world-writable") {
		t.Fatalf("Run: %v", err)
	}
}

// The doctor reports the caps, the zone, the directories and the switch
// (D3, D7, D8, D9).
func TestDoctorRuntimeChecks(t *testing.T) {
	savedLimits := raiseLimits
	t.Cleanup(func() { raiseLimits = savedLimits })
	raiseLimits = func() (connlimit.Limits, error) { return connlimit.FromNoFile(65536), nil }
	servers := filepath.Join(t.TempDir(), "servers")
	if err := os.Mkdir(servers, 0700); err != nil {
		t.Fatal(err)
	}
	checks := doctorChecks(t, "--servers-dir", servers, "--timezone", "Europe/Berlin")
	if ch := checks["connection_limits"]; ch.Status != doctor.OK || !strings.Contains(ch.Detail, "halvod not running; computed for this process: nofile 65536: http 26214, sftp 13107") {
		t.Fatalf("caps %+v", ch)
	}
	if ch := checks["timezone"]; ch.Status != doctor.OK || ch.Detail != "Europe/Berlin (flag)" {
		t.Fatalf("timezone %+v", ch)
	}
	if ch := checks["directories"]; ch.Status != doctor.OK {
		t.Fatalf("directories %+v", ch)
	}
	if ch := checks["remote_settings"]; ch.Status != doctor.OK || ch.Detail != "enabled" {
		t.Fatalf("remote settings %+v", ch)
	}
	if err := os.Chmod(servers, 0777); err != nil { //nolint:gosec // test: an unsafe directory
		t.Fatal(err)
	}
	checks = doctorChecks(t, "--servers-dir", servers, "--timezone", "Not/A_Zone", "--no-remote-settings")
	if ch := checks["timezone"]; ch.Status != doctor.Warning || !strings.Contains(ch.Detail, "UTC") {
		t.Fatalf("invalid zone %+v", ch)
	}
	if ch := checks["directories"]; ch.Status != doctor.Failed || !strings.Contains(ch.Detail, "--servers-dir "+servers+" is world-writable") {
		t.Fatalf("world-writable %+v", ch)
	}
	if ch := checks["remote_settings"]; !strings.Contains(ch.Detail, "disabled") || !strings.Contains(ch.Detail, "macvlan") {
		t.Fatalf("remote settings %+v", ch)
	}
}

// Review m2: a failed rotation never turns the log file off: records keep
// arriving in the active file, the rotation is retried after rotateRetry,
// and a file that cannot be opened is reopened after reopenInterval.
func TestRotatingFileRecoversFromFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "halvod.log")
	r, err := openRotatingFile(path, 100, 3)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1000, 0)
	r.now = func() time.Time { return clock }
	// The oldest slot <path>.2 is a non-empty directory: the rotation fails.
	if err = os.MkdirAll(filepath.Join(path+".2", "x"), 0700); err != nil {
		t.Fatal(err)
	}
	record := []byte(strings.Repeat("r", 59) + "\n")
	for range 4 {
		if _, err = r.Write(record); err != nil {
			t.Fatal("record lost after a failed rotation:", err)
		}
	}
	if b, _ := os.ReadFile(path); len(b) != 4*60 { //nolint:gosec // test: the rotator's own file
		t.Fatalf("active file %d bytes", len(b))
	}
	// Fixed: the next attempt after rotateRetry rotates.
	if err = os.RemoveAll(path + ".2"); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(rotateRetry)
	if _, err = r.Write(record); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".1"); len(b) != 4*60 { //nolint:gosec // test: the rotator's own file
		t.Fatalf("rotated file %d bytes", len(b))
	}
	// The active file cannot be opened: the write fails, then a reopen
	// within reopenInterval is not tried, after it the log resumes.
	_ = r.file.Close()
	r.file = nil
	if err = os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path, path+".tmp/old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Write(record); err == nil {
		t.Fatal("write to a directory succeeded")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Write(record); err == nil {
		t.Fatal("reopened within reopenInterval")
	}
	clock = clock.Add(reopenInterval)
	if _, err = r.Write(record); err != nil {
		t.Fatal("log not resumed:", err)
	}
	_ = r.Close()
	if _, err = r.Write(record); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

// Review n1: a pre-created wider log file is narrowed to 0600; a FIFO is
// refused without blocking.
func TestRotatingFileNarrowsModeAndRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "halvod.log")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil { //nolint:gosec // test: a too-wide file
		t.Fatal(err)
	}
	r, err := OpenRotatingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if info, _ := os.Stat(path); info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", info.Mode())
	}
	fifo := filepath.Join(dir, "fifo")
	if err = syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenRotatingFile(fifo); err == nil {
		t.Fatal("FIFO accepted")
	}
}

// Review m4: the doctor reports the running daemon's RLIMIT_NOFILE (from
// /proc/<pid>/limits of the PID halvod run recorded), not its own; a stale
// PID of another program is not trusted.
func TestDoctorReportsTheDaemonsLimit(t *testing.T) {
	state, proc := t.TempDir(), t.TempDir()
	saved := procRoot
	t.Cleanup(func() { procRoot = saved })
	procRoot = proc
	recordDaemonPID(state)
	pid := strconv.Itoa(os.Getpid())
	if err := os.MkdirAll(filepath.Join(proc, pid), 0700); err != nil {
		t.Fatal(err)
	}
	limits := "Limit                     Soft Limit           Hard Limit           Units\nMax cpu time              unlimited            unlimited            seconds\nMax open files            4096                 524288               files\n"
	if err := os.WriteFile(filepath.Join(proc, pid, "limits"), []byte(limits), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte("/usr/bin/halvod\x00run\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	if ch := connectionLimitsCheck(state); ch.Status != doctor.OK || ch.Detail != "halvod (pid "+pid+") nofile 4096: http 1638, sftp 819" {
		t.Fatalf("%+v", ch)
	}
	if err := os.WriteFile(filepath.Join(proc, pid, "cmdline"), []byte("/usr/bin/bash\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	if ch := connectionLimitsCheck(state); !strings.Contains(ch.Detail, "halvod not running") {
		t.Fatalf("reused PID trusted: %+v", ch)
	}
}
