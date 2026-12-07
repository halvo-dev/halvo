package gatewayctl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

type fixture struct {
	t                    *testing.T
	spool, temp, results string
	dropIns, root, bases string
	quarantine           string
	pauses               int
	targets              map[string]Target
	calls                [][]string
	failSystemctl        bool
	logs                 bytes.Buffer
	helper               Helper
	client               Client
}

func canonicalTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base := canonicalTemp(t)
	f := &fixture{t: t, spool: filepath.Join(base, "spool"), temp: filepath.Join(base, "spool.tmp"), results: filepath.Join(base, "results"),
		dropIns: filepath.Join(base, "run-systemd"), bases: filepath.Join(base, "halvo-backups"), root: filepath.Join(base, "halvo-backups", "disk"),
		quarantine: filepath.Join(base, "quarantine"), targets: map[string]Target{}}
	for _, d := range []string{f.spool, f.temp, f.bases, f.root} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(f.quarantine, 0o700); err != nil {
		t.Fatal(err)
	}
	f.helper = Helper{Spool: f.spool, Results: f.results, DropIns: f.dropIns, HalvoUID: os.Getuid(),
		Lookup: func(_ context.Context, id string) (Target, error) {
			tg, ok := f.targets[id]
			if !ok {
				return Target{}, ErrUnknownTarget
			}
			return tg, nil
		},
		Systemctl: func(_ context.Context, args ...string) error {
			f.calls = append(f.calls, args)
			if f.failSystemctl {
				return errors.New("exit status 1")
			}
			return nil
		},
		HalvoGID: os.Getgid(), Bases: []string{f.bases}, Quarantine: f.quarantine, RootOwner: os.Getuid(),
		Pause:  func(context.Context, time.Duration) error { f.pauses++; return nil },
		Logger: slog.New(slog.NewTextHandler(&f.logs, nil)),
	}
	// The client's wait runs the helper, as halvo-gateway.path would.
	f.client = Client{Spool: f.spool, Temp: f.temp, Results: f.results, Timeout: time.Minute,
		Wait: func(ctx context.Context, _ time.Duration) error { return f.helper.Run(ctx) }}
	return f
}

func (f *fixture) spoolEmpty() {
	f.t.Helper()
	for _, d := range []string{f.spool, f.temp} {
		entries, err := os.ReadDir(d)
		if err != nil || len(entries) != 0 {
			f.t.Fatalf("%s not empty: %v %v", d, entries, err)
		}
	}
}

// SPEC-0012 D55: a gateway_disk upstream gets its root drop-in before the
// unit operation; the proxy and S3 upstreams get none; reload is
// reload-or-restart; an unchanged drop-in needs no daemon-reload.
func TestRequestsRunTheUnitOperation(t *testing.T) {
	f := newFixture(t)
	disk, s3 := ids.New(ids.BackupTarget), ids.New(ids.BackupTarget)
	f.targets[disk] = Target{Kind: KindDisk, Root: f.root}
	f.targets[s3] = Target{Kind: KindS3}
	ctx := t.Context()

	if err := f.client.Do(ctx, Request{TargetID: disk, Unit: UnitUpstream, Verb: VerbReload}); err != nil {
		t.Fatal(err)
	}
	unit := "halvo-backup-gateway@" + disk + ".service"
	want := [][]string{{"daemon-reload"}, {"reload-or-restart", "--", unit}}
	if !slices.EqualFunc(f.calls, want, slices.Equal) {
		t.Fatalf("calls %v", f.calls)
	}
	dropIn, err := os.ReadFile(filepath.Join(f.dropIns, unit+".d", dropInName)) //nolint:gosec // the test's directory
	if err != nil || !strings.Contains(string(dropIn), "\n[Service]\nReadWritePaths="+f.root+"\n") {
		t.Fatalf("drop-in %q %v", dropIn, err)
	}
	f.spoolEmpty()

	f.calls = nil
	if err := f.client.Do(ctx, Request{TargetID: disk, Unit: UnitUpstream, Verb: VerbRestart}); err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(f.calls, [][]string{{"restart", "--", unit}}, slices.Equal) {
		t.Fatalf("unchanged drop-in: calls %v", f.calls)
	}

	f.calls = nil
	if err := f.client.Do(ctx, Request{TargetID: s3, Unit: UnitProxy, Verb: VerbStart}); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Do(ctx, Request{TargetID: s3, Unit: UnitUpstream, Verb: VerbRestart}); err != nil {
		t.Fatal(err)
	}
	want = [][]string{{"start", "--", "halvo-backup-gateway-proxy@" + s3 + ".service"}, {"restart", "--", "halvo-backup-gateway@" + s3 + ".service"}}
	if !slices.EqualFunc(f.calls, want, slices.Equal) {
		t.Fatalf("s3 calls %v", f.calls)
	}
	if _, err := os.Stat(filepath.Join(f.dropIns, "halvo-backup-gateway@"+s3+".service.d")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an S3 upstream got a root drop-in")
	}
	f.spoolEmpty()
}

// Refusals: unknown or node_local targets, unsafe roots and a failing
// systemctl are answered, never applied, and the spool still empties.
func TestRefusedRequests(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	local, disk := ids.New(ids.BackupTarget), ids.New(ids.BackupTarget)
	f.targets[local] = Target{Kind: "node_local"}
	f.targets[disk] = Target{Kind: KindDisk, Root: "/etc/halvo"}
	// Review R1: a root that overlaps another target's root.
	nested := ids.New(ids.BackupTarget)
	f.targets[nested] = Target{Kind: KindDisk, Root: f.root, OtherRoots: []string{f.bases + "/other", filepath.Dir(f.root)}}
	for _, r := range []Request{
		{TargetID: ids.New(ids.BackupTarget), Unit: UnitUpstream, Verb: VerbStart},
		{TargetID: local, Unit: UnitProxy, Verb: VerbStart},
		{TargetID: disk, Unit: UnitUpstream, Verb: VerbStart},
		{TargetID: nested, Unit: UnitUpstream, Verb: VerbStart},
	} {
		if err := f.client.Do(ctx, r); !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), ResultRefused) {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("refused requests ran systemctl: %v", f.calls)
	}
	f.targets[local] = Target{Kind: KindS3}
	f.failSystemctl = true
	if err := f.client.Do(ctx, Request{TargetID: local, Unit: UnitProxy, Verb: VerbReload}); !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), ResultFailed) {
		t.Fatalf("failing systemctl: %v", err)
	}
	f.spoolEmpty()
	if !strings.Contains(f.logs.String(), "gateway request dropped") {
		t.Fatal("refusals were not logged")
	}
	// The client refuses an invalid request before queuing it.
	for _, r := range []Request{{TargetID: "bkt_../x", Unit: UnitUpstream, Verb: VerbStart}, {TargetID: disk, Unit: "halvo", Verb: VerbStart}, {TargetID: disk, Unit: UnitProxy, Verb: "stop"}} {
		if err := f.client.Do(ctx, r); err == nil || errors.Is(err, ErrNotApplied) {
			t.Fatalf("%+v queued: %v", r, err)
		}
	}
}

// Whatever lands in the spool (bad names, JSON, sizes, symlinks,
// directories) is removed without a unit operation.
func TestSpoolGarbageIsDropped(t *testing.T) {
	f := newFixture(t)
	target := ids.New(ids.BackupTarget)
	f.targets[target] = Target{Kind: KindS3}
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(f.spool, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := strings.Repeat("a", 32) + ".json"
	write("note.txt", `{}`)
	write(name, `{"target_id":"`+target+`","unit":"proxy","verb":"stop"}`)
	write(strings.Repeat("b", 32)+".json", `{"target_id":"`+target+`","unit":"proxy","verb":"start","extra":1}`)
	write(strings.Repeat("c", 32)+".json", `{"target_id":"`+target+`","unit":"proxy","verb":"start"} {}`)
	write(strings.Repeat("d", 32)+".json", strings.Repeat(" ", MaxRequestBytes+1))
	outside := filepath.Join(f.root, "elsewhere.json")
	if err := os.WriteFile(outside, []byte(`{"target_id":"`+target+`","unit":"proxy","verb":"start"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.spool, strings.Repeat("e", 32)+".json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.spool, strings.Repeat("f", 32)+".json"), 0o750); err != nil {
		t.Fatal(err)
	}
	// A non-empty directory cannot be removed without reading it; it is
	// renamed into the quarantine instead (review R3).
	poison := filepath.Join(f.spool, "poison")
	if err := os.MkdirAll(filepath.Join(poison, "deep", "deeper"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(poison, "deep", "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.helper.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("garbage ran systemctl: %v", f.calls)
	}
	// Everything is gone: the empty directory removed, the non-empty one
	// quarantined with its contents untouched.
	f.spoolEmpty()
	held, _ := os.ReadDir(f.quarantine)
	if len(held) != 1 {
		t.Fatalf("quarantine: %v", held)
	}
	if _, err := os.Stat(filepath.Join(f.quarantine, held[0].Name(), "deep", "file")); err != nil {
		t.Fatalf("quarantined contents: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the symlink target was touched")
	}
	res, err := os.ReadFile(filepath.Join(f.results, strings.Repeat("a", 32)))
	if err != nil || strings.TrimSpace(string(res)) != ResultRefused {
		t.Fatalf("refused result %q %v", res, err)
	}
}

// A spool owned by another user is not read.
func TestSpoolOwnerIsChecked(t *testing.T) {
	f := newFixture(t)
	f.helper.HalvoUID = os.Getuid() + 1
	if err := f.helper.Run(t.Context()); err == nil {
		t.Fatal("a foreign spool was read")
	}
}

// A client gives up when the helper never answers.
func TestClientTimesOut(t *testing.T) {
	f := newFixture(t)
	waits := 0
	c := f.client
	c.Timeout = time.Hour
	c.Wait = func(ctx context.Context, _ time.Duration) error {
		waits++
		if waits == 3 {
			return context.DeadlineExceeded
		}
		return nil
	}
	err := c.Do(t.Context(), Request{TargetID: ids.New(ids.BackupTarget), Unit: UnitUpstream, Verb: VerbStart})
	if !errors.Is(err, ErrNotApplied) || waits != 3 {
		t.Fatalf("%v after %d waits", err, waits)
	}
	entries, _ := os.ReadDir(f.spool)
	if len(entries) != 1 {
		t.Fatalf("the request was not queued: %v", entries)
	}
}

// The root checks of the drop-in (D55, D57: below a base, canonical,
// owned by root or the panel user, not writable by group or others).
func TestCheckRoot(t *testing.T) {
	base := canonicalTemp(t)
	uid := os.Getuid()
	mk := func(name string, mode os.FileMode) string {
		p := filepath.Join(base, name)
		if err := os.Mkdir(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bases := []string{mk("halvo-backups", 0o750)}
	good := mk("halvo-backups/good", 0o750)
	open := mk("halvo-backups/open", 0o777)
	outside := mk("outside", 0o750)
	link := filepath.Join(bases[0], "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := walkRoot(good, bases, uid, uid, 0, false); err != nil {
		t.Fatalf("good root: %v", err)
	}
	for _, root := range []string{"", "relative", good + "/", good + "/../good", "/", bases[0], good + " x", good + "%i", good + "\nExecStart=/bin/sh",
		outside, "/etc/halvo", "/var/lib/halvo", "/var/lib/halvo/panel", filepath.Join(bases[0], "missing"), link, open} {
		if err := walkRoot(root, bases, uid, uid, 0, false); err == nil {
			t.Errorf("accepted %q", root)
		}
	}
	// Nested roots: every directory between the base and the root must be
	// the trusted owner's and not group- or world-writable, never a link.
	nested := mk("halvo-backups/parent", 0o755)
	mk("halvo-backups/parent/root", 0o700)
	if err := walkRoot(nested+"/root", bases, uid, uid, 0, false); err != nil {
		t.Fatalf("nested root: %v", err)
	}
	mk("halvo-backups/writable", 0o775)
	mk("halvo-backups/writable/root", 0o700)
	if err := os.Symlink(nested, filepath.Join(bases[0], "linked")); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{bases[0] + "/writable/root", bases[0] + "/linked/root"} {
		if err := walkRoot(root, bases, uid, uid, 0, false); err == nil {
			t.Errorf("accepted %q", root)
		}
	}
	// A base the trusted owner does not control is refused.
	if err := walkRoot(good, bases, uid+1, uid, 0, false); err == nil {
		t.Error("accepted a base of another owner")
	}
	// The packaged bases (D57).
	for root, want := range map[string]bool{"/srv/halvo-backups/a": true, "/var/lib/halvo/backup-targets/a/b": true, "/srv/halvo-backups": false,
		"/var/lib/halvo/backup-targets": false, "/var/lib/halvo/panel": false, "/srv/halvo-backups-x/a": false, "/srv/halvo-backups/../etc": false, "/tmp/backups": false} {
		if UnderBases(root, DiskRootBases()) != want {
			t.Errorf("UnderBases(%q) != %v", root, want)
		}
	}
}

// D57: the helper creates a missing gateway_disk root (owner panel user,
// 0700) in an existing, safe parent before the upstream starts; it never
// creates parents, follows a symlinked parent or touches an existing root.
func TestHelperCreatesMissingRoot(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	fresh := filepath.Join(f.bases, "fresh")
	target := ids.New(ids.BackupTarget)
	f.targets[target] = Target{Kind: KindDisk, Root: fresh}
	if err := f.client.Do(ctx, Request{TargetID: target, Unit: UnitUpstream, Verb: VerbReload}); err != nil {
		t.Fatalf("%v\n%s", err, f.logs.String())
	}
	info, err := os.Stat(fresh)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("created root: %v %v", info, err)
	}
	if !slices.EqualFunc(f.calls, [][]string{{"daemon-reload"}, {"reload-or-restart", "--", "halvo-backup-gateway@" + target + ".service"}}, slices.Equal) {
		t.Fatalf("calls %v", f.calls)
	}
	// An existing root keeps its mode.
	if err := os.Chmod(fresh, 0o750); err != nil { //nolint:gosec // a directory mode under test
		t.Fatal(err)
	}
	if err := f.client.Do(ctx, Request{TargetID: target, Unit: UnitUpstream, Verb: VerbRestart}); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(fresh); info.Mode().Perm() != 0o750 {
		t.Fatalf("an existing root was changed: %v", info.Mode())
	}
	// Refused: a missing parent, a symlinked parent, an unsafe parent and a
	// root outside the bases; nothing is created and systemctl never runs.
	elsewhere := canonicalTemp(t)
	if err := os.Symlink(elsewhere, filepath.Join(f.bases, "via-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(f.bases, "open"), 0o750); err != nil || os.Chmod(filepath.Join(f.bases, "open"), 0o777) != nil { //nolint:gosec // the unsafe mode under test
		t.Fatal("open parent")
	}
	f.calls = nil
	for _, root := range []string{filepath.Join(f.bases, "no", "parent"), filepath.Join(f.bases, "via-link", "root"), filepath.Join(f.bases, "open", "root"), filepath.Join(elsewhere, "root")} {
		id := ids.New(ids.BackupTarget)
		f.targets[id] = Target{Kind: KindDisk, Root: root}
		if err := f.client.Do(ctx, Request{TargetID: id, Unit: UnitUpstream, Verb: VerbStart}); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("%s: %v", root, err)
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was created", root)
		}
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 || len(f.calls) != 0 {
		t.Fatalf("refused roots: %v, calls %v", entries, f.calls)
	}
}

// Review R3: a flood of more than 4096 requests is handled in bounded runs:
// equal requests coalesce into one unit operation per target and unit, the
// result store stays bounded, the helper pauses while the spool is not
// empty, and every request is answered.
func TestRequestFloodIsBounded(t *testing.T) {
	f := newFixture(t)
	busy, other := ids.New(ids.BackupTarget), ids.New(ids.BackupTarget)
	f.targets[busy] = Target{Kind: KindS3}
	f.targets[other] = Target{Kind: KindS3}
	const n = 5000
	names := make([]string, 0, n)
	for i := range n {
		name := fmt.Sprintf("%032x", i)
		body := `{"target_id":"` + busy + `","unit":"proxy","verb":"reload"}`
		switch {
		case i%1000 == 0:
			body = `{"target_id":"` + busy + `","unit":"proxy","verb":"restart"}`
		case i%7 == 0:
			body = `{"target_id":"` + other + `","unit":"upstream","verb":"start"}`
		case i%11 == 0:
			body = `x`
		}
		if err := os.WriteFile(filepath.Join(f.spool, name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	runs := 0
	for ; runs < 10; runs++ {
		if entries, _ := os.ReadDir(f.spool); len(entries) == 0 {
			break
		}
		if err := f.helper.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.spoolEmpty()
	// 5000 entries need 20 passes of 256: two runs, the first one paced.
	if runs != 2 || f.pauses != 1 {
		t.Fatalf("runs %d, pauses %d", runs, f.pauses)
	}
	// At most one operation per target and unit and pass.
	if len(f.calls) > 2*20 {
		t.Fatalf("%d unit operations for %d requests", len(f.calls), n)
	}
	restarts := 0
	for _, c := range f.calls {
		if c[0] == "restart" {
			restarts++
		}
	}
	if restarts == 0 {
		t.Fatal("a restart was coalesced away into a weaker verb")
	}
	results, _ := os.ReadDir(f.results)
	if len(results) != maxResults {
		t.Fatalf("%d results kept, want the bound %d", len(results), maxResults)
	}
	counts := map[string]int{}
	for _, name := range names {
		if res, err := readResult(f.results, name); err == nil {
			counts[res]++
		}
	}
	if counts[ResultOK] == 0 || counts[ResultRefused] == 0 || counts[ResultOK]+counts[ResultRefused] != maxResults {
		t.Fatalf("results %v", counts)
	}
}

// Review R4: a stopped helper (ctx canceled by systemctl stop) runs no
// further unit operation.
func TestCancelledHelperRunsNothing(t *testing.T) {
	f := newFixture(t)
	target := ids.New(ids.BackupTarget)
	f.targets[target] = Target{Kind: KindS3}
	if err := os.WriteFile(filepath.Join(f.spool, strings.Repeat("a", 32)+".json"), []byte(`{"target_id":"`+target+`","unit":"proxy","verb":"start"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := f.helper.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls after stop: %v", f.calls)
	}
}

func TestParseRequest(t *testing.T) {
	id := ids.New(ids.BackupTarget)
	r, err := ParseRequest([]byte(`{"target_id":"` + id + `","unit":"proxy","verb":"reload"}`))
	if err != nil || r.UnitName() != "halvo-backup-gateway-proxy@"+id+".service" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, s := range []string{``, `[]`, `{"target_id":"` + id + `","unit":"proxy"}`, `{"target_id":"x","unit":"proxy","verb":"start"}`,
		// GA-02 (TASK-0231): "strictly" includes duplicate and case-folded
		// members, which encoding/json resolved silently.
		`{"target_id":"` + id + `","unit":"backup","unit":"proxy","verb":"reload"}`,
		`{"target_id":"` + id + `","Unit":"proxy","verb":"reload"}`} {
		if _, err := ParseRequest([]byte(s)); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
