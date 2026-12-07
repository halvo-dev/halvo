package gatewayctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	"golang.org/x/sys/unix"
)

// Target is what the helper needs of a backup target from the panel
// database.
type Target struct {
	// Kind is gateway_disk, gateway_s3 or node_local.
	Kind string
	// Root is a gateway_disk target's root directory ("" otherwise).
	Root string
	// OtherRoots are the roots of the other gateway_disk targets; a root
	// that equals, contains or lies below one of them is refused (R1).
	OtherRoots []string
}

// Overlaps reports whether root equals, contains or lies below one of
// others.
func Overlaps(root string, others []string) bool {
	within := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	for _, o := range others {
		if within(root, o) || within(o, root) {
			return true
		}
	}
	return false
}

// Target kinds served by the gateway units.
const (
	KindDisk = "gateway_disk"
	KindS3   = "gateway_s3"
)

// ErrUnknownTarget is returned by Lookup for an ID the database does not
// know.
var ErrUnknownTarget = errors.New("gatewayctl: unknown backup target")

// Helper handles the queued requests as root (halvo-gateway.service).
type Helper struct {
	// Spool, Results and DropIns default to SpoolDir, ResultDir and
	// DropInRoot.
	Spool, Results, DropIns string
	// HalvoUID owns the spool directory and every request in it; HalvoUID
	// and HalvoGID own a gateway_disk root the helper creates (D57).
	HalvoUID, HalvoGID int
	// Bases are the directories a gateway_disk root must lie below
	// (default DiskRootBases).
	Bases []string
	// RootOwner owns the bases, the directories between a base and a root
	// and the quarantine: 0 (root); unprivileged tests set their own UID.
	RootOwner int
	// Lookup reads a target from the panel database (ErrUnknownTarget when
	// it does not exist).
	Lookup func(ctx context.Context, targetID string) (Target, error)
	// Systemctl runs systemctl with args (fixed verbs, unit names built
	// from validated IDs, after "--").
	Systemctl func(ctx context.Context, args ...string) error
	// Quarantine holds spool entries the helper cannot remove (default
	// QuarantineDir; root-owned 0700, on the spool's file system).
	Quarantine string
	// Pause waits between runs under load (default a timer).
	Pause func(ctx context.Context, d time.Duration) error
	// CheckRoot checks a gateway_disk root (default walkRoot with Bases).
	CheckRoot func(root string, halvoUID int) error
	Logger    *slog.Logger
	// Now dates stale results (default time.Now).
	Now func() time.Time
}

// Bounds of one helper run (review R3). A run handles at most
// maxRounds × maxEntries spool entries; equal requests of a pass are
// coalesced into one unit operation per target and unit. When the spool is
// still not empty after a run (a flood, or entries the helper cannot
// remove), the helper pauses for pace before it exits, so the path unit
// starts at most about one run per second under load.
const (
	maxRounds     = 16
	maxEntries    = 256
	maxResults    = 4096
	maxQuarantine = 64
	resultTTL     = 10 * time.Minute
	pace          = time.Second
)

// Run handles the queued requests and returns an error only when the spool
// itself cannot be read; refused or failed requests are logged and
// answered, never retried. A canceled ctx (SIGTERM from systemctl stop,
// prerm) ends it before the next unit operation.
func (h Helper) Run(ctx context.Context) error {
	if h.Lookup == nil || h.Systemctl == nil {
		return errors.New("gatewayctl: missing dependency")
	}
	if h.Logger == nil {
		h.Logger = slog.Default()
	}
	if h.Now == nil {
		h.Now = time.Now
	}
	if h.Pause == nil {
		h.Pause = timerWait
	}
	if h.Bases == nil {
		h.Bases = DiskRootBases()
	}
	if h.CheckRoot == nil {
		bases := h.Bases
		owner := h.RootOwner
		h.CheckRoot = func(root string, uid int) error { return walkRoot(root, bases, owner, uid, 0, false) }
	}
	spool, results, dropIns, quarantine := h.Spool, h.Results, h.DropIns, h.Quarantine
	if spool == "" {
		spool = SpoolDir
	}
	if results == "" {
		results = ResultDir
	}
	if dropIns == "" {
		dropIns = DropInRoot
	}
	if quarantine == "" {
		quarantine = QuarantineDir
	}
	if err := os.MkdirAll(results, 0o755); err != nil { //nolint:gosec // results hold no secret; the client (halvo) reads them
		return fmt.Errorf("gatewayctl: results: %w", err)
	}
	h.limitResults(results)
	defer h.limitResults(results)
	for range maxRounds {
		if ctx.Err() != nil {
			return nil
		}
		removed, seen, err := h.pass(ctx, spool, results, dropIns, quarantine)
		if err != nil {
			return err
		}
		if seen == 0 {
			return nil
		}
		if removed == 0 {
			break
		}
	}
	if err := h.Pause(ctx, pace); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// group is the coalesced requests of one target and unit in a pass.
type group struct {
	verb  string
	names []string
}

// strength orders the verbs: a restart covers a reload, a reload
// (reload-or-restart) covers a start.
var strength = map[string]int{VerbStart: 1, VerbReload: 2, VerbRestart: 3}

// pass handles the entries present now; it returns how many it removed
// and how many it saw.
func (h Helper) pass(ctx context.Context, spool, results, dropIns, quarantine string) (removed, seen int, err error) {
	fd, err := unix.Open(spool, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("gatewayctl: spool: %w", err)
	}
	dir := os.NewFile(uintptr(fd), spool)
	defer func() { _ = dir.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, 0, fmt.Errorf("gatewayctl: spool: %w", err)
	}
	if int(st.Uid) != h.HalvoUID || st.Mode&0o002 != 0 {
		return 0, 0, fmt.Errorf("gatewayctl: spool %s must be owned by the panel user and not world-writable", spool)
	}
	names, err := dir.Readdirnames(maxEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, fmt.Errorf("gatewayctl: spool: %w", err)
	}
	groups := map[[2]string]*group{}
	var order [][2]string
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		r, rerr := h.take(fd, name)
		if h.remove(ctx, fd, name, quarantine) {
			removed++
		}
		m := requestName.FindStringSubmatch(name)
		if rerr != nil {
			h.Logger.WarnContext(ctx, "gateway request dropped", "error", rerr.Error())
			if m != nil {
				h.answer(results, m[1], ResultRefused)
			}
			continue
		}
		k := [2]string{r.TargetID, r.Unit}
		g := groups[k]
		if g == nil {
			g = &group{verb: r.Verb}
			groups[k] = g
			order = append(order, k)
		}
		if strength[r.Verb] > strength[g.verb] {
			g.verb = r.Verb
		}
		g.names = append(g.names, m[1])
	}
	for _, k := range order {
		g := groups[k]
		res := ResultFailed
		if ctx.Err() == nil {
			res = h.apply(ctx, Request{TargetID: k[0], Unit: k[1], Verb: g.verb}, dropIns)
		}
		for _, n := range g.names {
			h.answer(results, n, res)
		}
	}
	return removed, len(names), nil
}

// take reads one spool entry (the caller removes it).
func (h Helper) take(dirfd int, name string) (Request, error) {
	if requestName.FindStringSubmatch(name) == nil {
		return Request{}, errors.New("unexpected spool entry name")
	}
	rfd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return Request{}, fmt.Errorf("open: %w", err)
	}
	f := os.NewFile(uintptr(rfd), name)
	defer func() { _ = f.Close() }()
	var st unix.Stat_t
	if err := unix.Fstat(rfd, &st); err != nil {
		return Request{}, err
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return Request{}, errors.New("not a regular file")
	case int(st.Uid) != h.HalvoUID:
		return Request{}, fmt.Errorf("owned by uid %d", st.Uid)
	case st.Size > MaxRequestBytes:
		return Request{}, fmt.Errorf("%d bytes", st.Size)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxRequestBytes+1))
	if err != nil {
		return Request{}, err
	}
	return ParseRequest(data)
}

// remove takes one entry out of the spool, valid or not, so the spool
// empties and halvo-gateway.path does not start again for it: a file or
// an empty directory is removed; a non-empty directory is renamed, without
// reading it, into the root-owned quarantine on the same file system
// (at most maxQuarantine entries; beyond that it stays and the helper's
// pace bounds the runs).
func (h Helper) remove(ctx context.Context, dirfd int, name, quarantine string) bool {
	err := unix.Unlinkat(dirfd, name, 0)
	if errors.Is(err, unix.EISDIR) || errors.Is(err, unix.EPERM) {
		err = unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR)
	}
	if err == nil || errors.Is(err, unix.ENOENT) {
		return true
	}
	qfd, qerr := unix.Open(quarantine, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if qerr != nil {
		h.Logger.ErrorContext(ctx, "gateway spool entry cannot be removed and there is no quarantine", "error", qerr.Error())
		return false
	}
	q := os.NewFile(uintptr(qfd), quarantine)
	defer func() { _ = q.Close() }()
	var st unix.Stat_t
	if unix.Fstat(qfd, &st) != nil || int(st.Uid) != h.RootOwner || st.Mode&0o077 != 0 {
		h.Logger.ErrorContext(ctx, "gateway quarantine must be a root-owned 0700 directory")
		return false
	}
	held, _ := q.Readdirnames(maxQuarantine + 1)
	if len(held) >= maxQuarantine {
		h.Logger.ErrorContext(ctx, "gateway quarantine is full; a spool entry stays", "quarantine", quarantine)
		return false
	}
	target := fmt.Sprintf("%d-%d", h.Now().UnixNano(), len(held))
	if err := unix.Renameat(dirfd, name, qfd, target); err != nil {
		h.Logger.ErrorContext(ctx, "gateway spool entry cannot be quarantined", "error", err.Error())
		return false
	}
	h.Logger.WarnContext(ctx, "gateway spool entry quarantined", "quarantine", quarantine, "entry", target)
	return true
}

// apply runs one valid request and returns its result.
func (h Helper) apply(ctx context.Context, r Request, dropIns string) string {
	log := h.Logger.With("target_id", r.TargetID, "unit", r.Unit, "verb", r.Verb)
	t, err := h.Lookup(ctx, r.TargetID)
	if err != nil {
		log.WarnContext(ctx, "gateway request dropped", "error", err.Error())
		return ResultRefused
	}
	if t.Kind != KindDisk && t.Kind != KindS3 {
		log.WarnContext(ctx, "gateway request dropped", "error", "the target has no gateway (kind "+t.Kind+")")
		return ResultRefused
	}
	unit := r.UnitName()
	if r.Unit == UnitUpstream {
		changed, err := h.writeDropIn(dropIns, unit, t)
		if err != nil {
			log.WarnContext(ctx, "gateway request dropped", "error", err.Error())
			return ResultRefused
		}
		if changed {
			if err := h.Systemctl(ctx, "daemon-reload"); err != nil {
				log.ErrorContext(ctx, "systemctl daemon-reload failed", "error", err.Error())
				return ResultFailed
			}
		}
	}
	op := map[string]string{VerbStart: "start", VerbRestart: "restart", VerbReload: "reload-or-restart"}[r.Verb]
	if err := h.Systemctl(ctx, op, "--", unit); err != nil {
		log.ErrorContext(ctx, "gateway unit operation failed", "error", err.Error())
		return ResultFailed
	}
	log.InfoContext(ctx, "gateway unit operation done")
	return ResultOK
}

// dropInName is the helper's drop-in inside <unit>.d/.
const dropInName = "50-halvo-root.conf"

// writeDropIn writes (or, for an S3 target, removes) the upstream's
// ReadWritePaths= drop-in and reports whether it changed.
func (h Helper) writeDropIn(dropIns, unit string, t Target) (bool, error) {
	dir := filepath.Join(dropIns, unit+".d")
	path := filepath.Join(dir, dropInName)
	old, err := os.ReadFile(path) //nolint:gosec // the helper's own drop-in, built from a validated unit name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if t.Kind == KindDisk && Overlaps(t.Root, t.OtherRoots) {
		return false, refuse("overlaps the root of another target")
	}
	if t.Kind != KindDisk {
		if old == nil {
			return false, nil
		}
		return true, os.Remove(path)
	}
	// D57: every upstream request may start the unit, so a missing root is
	// created first; the panel never creates one.
	if err := walkRoot(t.Root, h.Bases, h.RootOwner, h.HalvoUID, h.HalvoGID, true); err != nil {
		return false, err
	}
	if err := h.CheckRoot(t.Root, h.HalvoUID); err != nil {
		return false, err
	}
	content := "# Written by halvo backup-gateway-helper (SPEC-0012 D55).\n[Service]\nReadWritePaths=" + t.Root + "\n"
	if string(old) == content {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // systemd unit directories are world-readable
		return false, err
	}
	// A unit drop-in, no secret: world-readable like every unit file.
	if err := atomicfile.WriteFile(path, []byte(content), atomicfile.Options{Perm: 0o644}); err != nil {
		return false, err
	}
	return true, nil
}

// answer writes the result of request name atomically.
func (h Helper) answer(results, name, res string) {
	// A result word, no secret; the client polls for it and a crash ends
	// the request anyway, so it needs no fsync, only an atomic rename.
	if err := atomicfile.WriteFile(filepath.Join(results, name), []byte(res+"\n"), atomicfile.Options{Perm: 0o644, Volatile: true}); err != nil {
		h.Logger.Error("gateway result not written", "error", err.Error())
	}
}

// limitResults bounds the result store (review R3): it reads at most
// 2 × maxResults entries, removes those older than resultTTL and then the
// oldest beyond maxResults.
func (h Helper) limitResults(results string) {
	d, err := os.Open(results) //nolint:gosec // the helper's own result directory
	if err != nil {
		return
	}
	entries, _ := d.ReadDir(2 * maxResults)
	_ = d.Close()
	type kept struct {
		name string
		at   time.Time
	}
	var keep []kept
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if h.Now().Sub(info.ModTime()) > resultTTL {
			_ = os.Remove(filepath.Join(results, e.Name()))
			continue
		}
		keep = append(keep, kept{e.Name(), info.ModTime()})
	}
	if len(keep) <= maxResults {
		return
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].at.Before(keep[j].at) })
	for _, k := range keep[:len(keep)-maxResults] {
		_ = os.Remove(filepath.Join(results, k.name))
	}
}

// rootChars are the characters a root may use in a drop-in without
// quoting or specifier expansion (no whitespace, quotes, backslash, %).
var rootChars = regexp.MustCompile(`^/[A-Za-z0-9._/@:+=,-]*$`)

// DiskRootBases are the directories a gateway_disk root must lie strictly
// below (SPEC-0012 D57): halvo.service and the upstream unit have exactly
// these as ReadWritePaths= (the first one optional), because the panel
// writes below a root for good (probes, recovery files, restic forget and
// prune, repository deletion) and its ReadWritePaths= only change at a
// restart. Another disk is mounted at /srv/halvo-backups.
func DiskRootBases() []string { return []string{"/srv/halvo-backups", "/var/lib/halvo/backup-targets"} }

// UnderBases reports whether root is a clean absolute path strictly below
// one of bases (a lexical check; the helper also checks the file system).
func UnderBases(root string, bases []string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return false
	}
	for _, b := range bases {
		if strings.HasPrefix(root, b+"/") {
			return true
		}
	}
	return false
}

// CheckRoot is the helper's check of a gateway_disk root before it becomes
// writable for the upstream (SPEC-0012 D55, D57; review R1): the panel's
// rule (a clean absolute path without NUL, at most 4096 bytes, strictly
// below a base of DiskRootBases; Service.SaveTarget), characters that need
// no quoting in a unit file, and a file system walk from the base with
// O_NOFOLLOW: the base and every directory between it and the root are
// root-owned and not writable by group or others, so the panel user can
// never rename or replace a granted path between this check and systemd's
// use of it (also across automatic restarts); the root itself is a
// directory owned by root or the panel user, not writable by group or
// others.
func CheckRoot(root string, halvoUID int) error {
	return walkRoot(root, DiskRootBases(), 0, halvoUID, 0, false)
}

func refuse(why string) error { return fmt.Errorf("gatewayctl: gateway_disk root refused: %s", why) }

// checkRootPath is the lexical part of the root checks; it returns the
// base the root lies below.
func checkRootPath(root string, bases []string) (string, error) {
	if len(root) == 0 || len(root) > 4096 || !filepath.IsAbs(root) || filepath.Clean(root) != root || strings.ContainsRune(root, 0) {
		return "", refuse("not a clean absolute path")
	}
	if root == "/" || !rootChars.MatchString(root) {
		return "", refuse("characters a unit file cannot hold")
	}
	for _, b := range bases {
		if strings.HasPrefix(root, b+"/") {
			return b, nil
		}
	}
	return "", refuse("not below " + strings.Join(bases, " or "))
}

// controlled reports whether st is a directory of the trusted owner that
// nobody else may write.
func controlled(st *unix.Stat_t, owner int) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFDIR && int(st.Uid) == owner && st.Mode&0o022 == 0
}

// walkRoot checks root (see CheckRoot); with create, a missing root (only
// the last component) is made with mkdirat in the opened parent, owned by
// the panel user with mode 0700 (D57). An existing root is never changed.
func walkRoot(root string, bases []string, owner, halvoUID, halvoGID int, create bool) error {
	base, err := checkRootPath(root, bases)
	if err != nil {
		return err
	}
	if canonical, err := filepath.EvalSymlinks(base); err != nil || canonical != base {
		return refuse("the base " + base + " is missing or not its canonical path")
	}
	fd, err := unix.Open(base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return refuse("the base " + base + " cannot be opened")
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || !controlled(&st, owner) {
		_ = unix.Close(fd)
		return refuse("the base " + base + " must be a root-owned directory nobody else may write")
	}
	parts := strings.Split(strings.TrimPrefix(root, base+"/"), "/")
	for _, name := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(fd)
		if err != nil {
			return refuse("a directory between the base and the root is missing or a symbolic link")
		}
		fd = next
		if err := unix.Fstat(fd, &st); err != nil || !controlled(&st, owner) {
			_ = unix.Close(fd)
			return refuse("the directories between the base and the root must be root-owned and not writable by group or others")
		}
	}
	defer func() { _ = unix.Close(fd) }()
	name := parts[len(parts)-1]
	err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) && create {
		switch merr := unix.Mkdirat(fd, name, 0o700); {
		case merr == nil:
			// The mode is set while root still owns it (no CAP_FOWNER
			// needed); only the directory just made is chowned.
			if err := unix.Fchmodat(fd, name, 0o700, 0); err != nil {
				return fmt.Errorf("gatewayctl: mode of the gateway_disk root: %w", err)
			}
			if err := unix.Fchownat(fd, name, halvoUID, halvoGID, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return fmt.Errorf("gatewayctl: own the gateway_disk root: %w", err)
			}
		case errors.Is(merr, unix.EEXIST):
			// Made by someone else meanwhile: checked below, never changed.
		default:
			return fmt.Errorf("gatewayctl: create the gateway_disk root: %w", merr)
		}
		err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err != nil {
		return refuse("does not exist")
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return refuse("not a directory (or a symbolic link)")
	}
	if int(st.Uid) != owner && int(st.Uid) != halvoUID {
		return refuse(fmt.Sprintf("owned by uid %d", st.Uid))
	}
	if st.Mode&0o022 != 0 {
		return refuse("writable by group or others")
	}
	return nil
}
