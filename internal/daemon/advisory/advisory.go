// Package advisory is the daemon's runtime vulnerability warning (S-14,
// ADR-0030, SPEC-0012 D54): halvod fetches the signed advisory list from
// its own --release-url at start and every 6 h, keeps the verified copy in
// its state directory and matches the node's Docker, containerd, runc and
// kernel versions against it. A match only warns: a doctor check, a WARN
// log line, the NodeRuntimeReport fields and a node:runtime_vulnerable
// activity event when the matched set changes. Nothing is ever refused.
package advisory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/shared/release"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// State files below the daemon's state directory.
const (
	CacheFile  = "runtime-advisories.cache" // list, signatures and issued_at, one atomic generation
	ListFile   = "runtime-advisories.json"
	SigsFile   = "runtime-advisories.json.sigs"
	StatusFile = "runtime-advisories.status" // the last recorded matched IDs
)

// cacheMarker distinguishes first use from loss of an accepted generation.
// It is durable before any new generation is committed; a missing/corrupt
// cache thereafter requires operator recovery, never a reset of issued_at.
const cacheMarker = "runtime-advisories.initialized"

const maxCacheBytes = 2*(release.MaxAdvisoriesBytes+release.MaxSigsBytes) + 256

type cacheGeneration struct {
	IssuedAt time.Time `json:"issued_at"`
	Data     []byte    `json:"data"`
	Sigs     []byte    `json:"sigs"`
}

// RefreshInterval is the re-check cadence (D54).
const RefreshInterval = 6 * time.Hour

// MaxReported bounds the matches sent to the panel (NodeRuntimeReport).
const MaxReported = 32

// maxVersionBytes bounds a reported version string.
const maxVersionBytes = 64

// CheckID is the doctor check (NodeCheckId RUNTIME_ADVISORIES).
const CheckID = "runtime_advisories"

// List states (AdvisoryListState).
const (
	StateVerified    = "verified"
	StateOutdated    = "outdated"
	StateMissing     = "missing"
	StateKeysMissing = "keys_missing"
)

// Versions are the node's runtime component versions; "" is unknown.
type Versions struct {
	Docker, Containerd, Runc, Kernel string
}

// Map keys the versions by release component name.
func (v Versions) Map() map[string]string {
	return map[string]string{release.ComponentDocker: v.Docker, release.ComponentContainerd: v.Containerd,
		release.ComponentRunc: v.Runc, release.ComponentKernel: v.Kernel}
}

// Clean bounds every version to 64 bytes of printable ASCII (they come
// from Docker and the kernel and travel to the panel and the terminal).
func (v Versions) Clean() Versions {
	return Versions{Docker: clean(v.Docker), Containerd: clean(v.Containerd), Runc: clean(v.Runc), Kernel: clean(v.Kernel)}
}

func clean(s string) string {
	s = strings.Trim(s, " \t\r\n")
	if len(s) > maxVersionBytes {
		return ""
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return ""
		}
	}
	return s
}

// Result is one evaluation.
type Result struct {
	State    string
	IssuedAt time.Time // zero without a verified list
	Versions Versions
	Matches  []release.AdvisoryMatch // list order, at most MaxReported
	// Reason is why no list is verified (missing), for the doctor.
	Reason string
}

// IDs are the matched advisory IDs in list order.
func (r Result) IDs() []string {
	ids := make([]string, 0, len(r.Matches))
	for _, m := range r.Matches {
		ids = append(ids, m.ID)
	}
	return ids
}

// Equal reports whether two results report the same to the panel.
func (r Result) Equal(o Result) bool {
	if r.State != o.State || !r.IssuedAt.Equal(o.IssuedAt) || r.Versions != o.Versions || len(r.Matches) != len(o.Matches) {
		return false
	}
	for i := range r.Matches {
		a, b := r.Matches[i], o.Matches[i]
		if a.ID != b.ID || a.Severity != b.Severity || !slices.Equal(a.Matches, b.Matches) {
			return false
		}
	}
	return true
}

// Check is the doctor check: ok without a match on a verified list, else a
// warning, never failed (ADR-0030).
func (r Result) Check() doctor.Check {
	c := doctor.Check{ID: CheckID, Status: doctor.OK}
	var details, fixes []string
	for _, m := range r.Matches {
		parts := make([]string, 0, len(m.Matches))
		updates := make([]string, 0, len(m.Matches))
		for _, cm := range m.Matches {
			parts = append(parts, cm.Component+" "+cm.Installed+" (fixed in "+cm.Fixed+")")
			updates = append(updates, cm.Component+" to "+cm.Fixed+" or newer")
		}
		details = append(details, m.ID+" "+m.Severity+": "+strings.Join(parts, ", "))
		fixes = append(fixes, m.ID+": update "+strings.Join(updates, " or "))
	}
	switch r.State {
	case StateOutdated:
		details = append(details, "advisory list outdated (issued "+r.IssuedAt.UTC().Format(time.DateOnly)+")")
		fixes = append(fixes, "check that --release-url is reachable; the list is re-fetched every 6 h")
	case StateMissing:
		reason := "no verified advisory list yet"
		if r.Reason != "" {
			reason += ": " + r.Reason
		}
		details = append(details, reason)
		fixes = append(fixes, "check that --release-url is reachable; the list is fetched at start and every 6 h")
	case StateKeysMissing:
		details = append(details, "release keys missing: no advisory list can be verified")
		fixes = append(fixes, "install an official halvod release")
	}
	if len(r.Matches) > 0 {
		fixes = append(fixes, "or apply your distribution's patched package; servers keep running (warn only)")
	}
	if len(details) > 0 {
		c.Status, c.Detail, c.Fix = doctor.Warning, strings.Join(details, "; "), strings.Join(fixes, "; ")
	} else {
		c.Detail = "no known vulnerability (list issued " + r.IssuedAt.UTC().Format(time.DateOnly) + ")"
	}
	return c
}

var protoComponents = map[string]daemonv1.RuntimeComponent{
	release.ComponentDocker: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_DOCKER, release.ComponentContainerd: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_CONTAINERD,
	release.ComponentRunc: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, release.ComponentKernel: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_KERNEL,
}

var protoSeverities = map[string]daemonv1.AdvisorySeverity{
	release.SeverityLow: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_LOW, release.SeverityMedium: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_MEDIUM,
	release.SeverityHigh: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH, release.SeverityCritical: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_CRITICAL,
}

var protoStates = map[string]daemonv1.AdvisoryListState{
	StateVerified: daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED, StateOutdated: daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_OUTDATED,
	StateMissing: daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_MISSING, StateKeysMissing: daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_KEYS_MISSING,
}

// Fill sets the D54 fields of a NodeRuntimeReport.
func (r Result) Fill(rep *daemonv1.NodeRuntimeReport) {
	rep.RuntimeVersions = &daemonv1.RuntimeVersions{Docker: r.Versions.Docker, Containerd: r.Versions.Containerd, Runc: r.Versions.Runc, Kernel: r.Versions.Kernel}
	rep.AdvisoryList = protoStates[r.State]
	if !r.IssuedAt.IsZero() {
		rep.AdvisoriesIssuedAt = timestamppb.New(r.IssuedAt)
	}
	for _, m := range r.Matches {
		pm := &daemonv1.RuntimeAdvisoryMatch{Id: m.ID, Severity: protoSeverities[m.Severity]}
		for _, cm := range m.Matches {
			pm.Matches = append(pm.Matches, &daemonv1.RuntimeComponentMatch{Component: protoComponents[cm.Component], Installed: cm.Installed, Fixed: cm.Fixed})
		}
		rep.RuntimeAdvisories = append(rep.RuntimeAdvisories, pm)
	}
}

// Evaluate matches versions against the cached list in stateDir; it reads
// only and never fetches (halvod doctor). verifierErr is the error of
// release.NewBuiltinVerifier.
func Evaluate(stateDir string, v *release.Verifier, verifierErr error, versions Versions) Result {
	r := Result{Versions: versions.Clean()}
	if v == nil {
		r.State = StateKeysMissing
		if verifierErr != nil && !errors.Is(verifierErr, release.ErrKeysMissing) {
			r.State, r.Reason = StateMissing, verifierErr.Error()
		}
		return r
	}
	va, err := loadCached(stateDir, v)
	if err != nil {
		r.State = StateMissing
		if !errors.Is(err, os.ErrNotExist) {
			r.Reason = "the cached list is invalid"
		}
		return r
	}
	r.State, r.IssuedAt = StateVerified, va.IssuedAt()
	if va.Outdated() {
		r.State = StateOutdated
	}
	r.Matches = va.Match(r.Versions.Map())
	if len(r.Matches) > MaxReported {
		r.Matches = r.Matches[:MaxReported]
	}
	return r
}

// loadCached re-verifies the cached copy (signature, schema, bounds).
func loadCached(stateDir string, v *release.Verifier) (*release.VerifiedAdvisories, error) {
	root, err := os.OpenRoot(stateDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	raw, err := readBounded(root, CacheFile, maxCacheBytes)
	if err == nil {
		var g cacheGeneration
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&g); err != nil {
			return nil, fmt.Errorf("advisory: invalid cache: %w", err)
		}
		if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
			return nil, errors.New("advisory: trailing cache data")
		}
		va, err := v.VerifyRuntimeAdvisories(g.Data, g.Sigs, g.IssuedAt)
		if err != nil {
			return nil, err
		}
		if !g.IssuedAt.Equal(va.IssuedAt()) {
			return nil, errors.New("advisory: cache watermark differs from the signed issue time")
		}
		return va, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, err := root.Lstat(cacheMarker); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("advisory: accepted cache generation is missing")
	}
	// Read-only compatibility with the pre-envelope cache. Both absent is
	// first use; an incomplete or unverifiable pair must fail closed.
	data, dataErr := readBounded(root, ListFile, release.MaxAdvisoriesBytes)
	sigs, sigsErr := readBounded(root, SigsFile, release.MaxSigsBytes)
	if errors.Is(dataErr, os.ErrNotExist) && errors.Is(sigsErr, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if dataErr != nil || sigsErr != nil {
		return nil, errors.New("advisory: incomplete legacy cache")
	}
	return v.VerifyRuntimeAdvisories(data, sigs, time.Time{})
}

func encodeCache(data, sigs []byte, issued time.Time) ([]byte, error) {
	return json.Marshal(cacheGeneration{IssuedAt: issued, Data: data, Sigs: sigs})
}

func readBounded(root *os.Root, name string, limit int) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("advisory: %s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(buf) > limit {
		return nil, fmt.Errorf("advisory: %s exceeds %d bytes", name, limit)
	}
	return buf, nil
}

// Fetch downloads the list and its .sigs from the daemon's own release URL.
type Fetch func(ctx context.Context) (data, sigs []byte, err error)

// Checker runs the periodic check of halvod run.
type Checker struct {
	StateDir string
	// Verifier is release.NewBuiltinVerifier's result; VerifierErr its error.
	Verifier    *release.Verifier
	VerifierErr error
	// Fetch reaches --release-url; nil only matches the cached copy.
	Fetch    Fetch
	Versions func(ctx context.Context) Versions
	Logger   *slog.Logger
	// Record receives the matched IDs when they differ from the last
	// recorded set (node:runtime_vulnerable); nil records nothing.
	Record func(ctx context.Context, ids []string)

	refreshMu sync.Mutex // serialize verification and commit of every refresh
	mu        sync.Mutex
	last      Result
	done      bool
	changed   chan struct{}
	once      sync.Once
}

func (c *Checker) logger() *slog.Logger {
	if c.Logger == nil {
		return slog.Default()
	}
	return c.Logger
}

// Changed is signaled when a refresh changes the result.
func (c *Checker) Changed() <-chan struct{} {
	c.once.Do(func() { c.changed = make(chan struct{}, 1) })
	return c.changed
}

// Result returns the last refresh's result; before the first refresh it
// matches the cached copy without fetching, so a caller on the link path
// never waits for the network.
func (c *Checker) Result(ctx context.Context) Result {
	c.mu.Lock()
	done, last := c.done, c.last
	c.mu.Unlock()
	if !done {
		var versions Versions
		if c.Versions != nil {
			versions = c.Versions(ctx)
		}
		return Evaluate(c.StateDir, c.Verifier, c.VerifierErr, versions)
	}
	return last
}

// Refresh fetches and verifies a newer list, stores it, re-evaluates and
// warns. A failed fetch keeps the cached copy.
func (c *Checker) Refresh(ctx context.Context) Result {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if c.Fetch != nil && c.Verifier != nil {
		if err := c.update(ctx); err != nil {
			c.logger().Warn("runtime advisory list not updated; the cached copy stays in use", "error", err.Error())
		}
	}
	var versions Versions
	if c.Versions != nil {
		versions = c.Versions(ctx)
	}
	r := Evaluate(c.StateDir, c.Verifier, c.VerifierErr, versions)
	for _, m := range r.Matches {
		parts := make([]string, 0, len(m.Matches))
		for _, cm := range m.Matches {
			parts = append(parts, cm.Component+" "+cm.Installed+" < "+cm.Fixed)
		}
		c.logger().Warn("container runtime has a known vulnerability (S-14); servers keep running, update the host",
			"advisory", m.ID, "severity", m.Severity, "affected", strings.Join(parts, ", "))
	}
	if r.State != StateVerified {
		c.logger().Warn("runtime advisory list not verified", "state", r.State, "reason", r.Reason)
	}
	c.recordChange(ctx, r.IDs())
	c.Changed()
	c.mu.Lock()
	changed := !c.done || !c.last.Equal(r)
	c.last, c.done = r, true
	c.mu.Unlock()
	if changed {
		select {
		case c.changed <- struct{}{}:
		default:
		}
	}
	return r
}

// update fetches the list and accepts it if it verifies and is not older
// than the durable cached generation (D54 rollback protection).
func (c *Checker) update(ctx context.Context) error {
	data, sigs, err := c.Fetch(ctx)
	if err != nil {
		return err
	}
	var last time.Time
	if cached, err := loadCached(c.StateDir, c.Verifier); err == nil {
		last = cached.IssuedAt()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("advisory: cannot recover rollback watermark: %w", err)
	}
	va, err := c.Verifier.VerifyRuntimeAdvisories(data, sigs, last)
	if err != nil {
		return err
	}
	// Before guarding first use, migrate an intact legacy pair so a failed
	// subsequent write still has a complete verified fallback generation.
	if _, err := os.Lstat(filepath.Join(c.StateDir, CacheFile)); errors.Is(err, os.ErrNotExist) && !last.IsZero() {
		root, err := os.OpenRoot(c.StateDir)
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		oldData, err := readBounded(root, ListFile, release.MaxAdvisoriesBytes)
		if err != nil {
			return err
		}
		oldSigs, err := readBounded(root, SigsFile, release.MaxSigsBytes)
		if err != nil {
			return err
		}
		old, err := encodeCache(oldData, oldSigs, last)
		if err != nil {
			return err
		}
		if err := writeFile(c.StateDir, CacheFile, old); err != nil {
			return err
		}
	}
	if err := writeFile(c.StateDir, cacheMarker, []byte("1\n")); err != nil {
		return err
	}
	envelope, err := encodeCache(data, sigs, va.IssuedAt())
	if err != nil {
		return err
	}
	return writeFile(c.StateDir, CacheFile, envelope)
}

// recordChange calls Record when the matched IDs differ from the set
// recorded last (persisted, so a restart records nothing new).
func (c *Checker) recordChange(ctx context.Context, ids []string) {
	want := strings.Join(ids, ",")
	prev, err := os.ReadFile(filepath.Join(c.StateDir, StatusFile))
	if err == nil && string(prev) == want {
		return
	}
	if errors.Is(err, os.ErrNotExist) && want == "" {
		return // nothing matched before and nothing matches now
	}
	if c.Record != nil {
		c.Record(ctx, ids)
	}
	if err := writeFile(c.StateDir, StatusFile, []byte(want)); err != nil {
		c.logger().Warn("runtime advisory status not written", "error", err.Error())
	}
}

// Run re-checks every RefreshInterval until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	t := time.NewTicker(RefreshInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Refresh(ctx)
		}
	}
}

// writeFile replaces name in dir atomically (internal/shared/atomicfile:
// temp file, fsync, rename, directory fsync), 0600.
func writeFile(dir, name string, data []byte) error {
	return writeFileWith(dir, name, data, nil)
}

// writeFileWith exposes the last failure boundary before the rename for
// regression tests; the write and fsync failures are atomicfile's tests.
func writeFileWith(dir, name string, data []byte, beforeRename func() error) error {
	return atomicfile.WriteFile(filepath.Join(dir, name), data, atomicfile.Options{Perm: 0o600, BeforeRename: beforeRename})
}
