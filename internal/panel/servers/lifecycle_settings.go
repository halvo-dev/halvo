package servers

import (
	"context"
	"regexp"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// The lifecycle settings of a server (TASK-0535, SPEC-0017 D1, D2): the crash
// policy, the reaction to an out-of-memory kill, the time zone and what happens
// after a restart of the node.

// Bounds of the crash policy (SPEC-0017 D2).
const (
	MaxCrashLockSeconds  = 3600
	MaxCrashExcerptLines = 50
	maxTimezoneBytes     = 64
)

// CrashPolicy is the crash policy in force.
type CrashPolicy = infra.CrashPolicy

// CrashOverrides are a server's own values of its crash policy; a nil value
// follows the crash defaults of its node.
type CrashOverrides struct {
	Enabled          *bool  `json:"enabled,omitempty"`
	CleanExitIsCrash *bool  `json:"clean_exit_is_crash,omitempty"`
	LockSeconds      *int32 `json:"lock_seconds,omitempty"`
	ExcerptLines     *int32 `json:"excerpt_lines,omitempty"`
}

// Resolve returns the policy in force on a node with defaults d.
func (o CrashOverrides) Resolve(d CrashPolicy) CrashPolicy {
	if o.Enabled != nil {
		d.Enabled = *o.Enabled
	}
	if o.CleanExitIsCrash != nil {
		d.CleanExitIsCrash = *o.CleanExitIsCrash
	}
	if o.LockSeconds != nil {
		d.LockSeconds = *o.LockSeconds
	}
	if o.ExcerptLines != nil {
		d.ExcerptLines = *o.ExcerptLines
	}
	return d
}

func (o CrashOverrides) equal(p CrashOverrides) bool {
	return equalPtr(o.Enabled, p.Enabled) && equalPtr(o.CleanExitIsCrash, p.CleanExitIsCrash) &&
		equalPtr(o.LockSeconds, p.LockSeconds) && equalPtr(o.ExcerptLines, p.ExcerptLines)
}

func equalPtr[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// Override changes one own value: without Set it stays, and with a nil Value
// the server follows its node again.
type Override[T any] struct {
	Set   bool
	Value *T
}

func (o Override[T]) apply(cur *T) *T {
	if o.Set {
		return o.Value
	}
	return cur
}

// CrashOverridesUpdate is a parsed CrashPolicyOverrides.
type CrashOverridesUpdate struct {
	Enabled          Override[bool]
	CleanExitIsCrash Override[bool]
	LockSeconds      Override[int32]
	ExcerptLines     Override[int32]
}

// Apply returns cur with the changes of u.
func (u CrashOverridesUpdate) Apply(cur CrashOverrides) CrashOverrides {
	return CrashOverrides{
		Enabled: u.Enabled.apply(cur.Enabled), CleanExitIsCrash: u.CleanExitIsCrash.apply(cur.CleanExitIsCrash),
		LockSeconds: u.LockSeconds.apply(cur.LockSeconds), ExcerptLines: u.ExcerptLines.apply(cur.ExcerptLines),
	}
}

// Lifecycle are the lifecycle settings of a server.
type Lifecycle struct {
	Crash CrashOverrides
	// OOMKiller is panel data and never sent to the node.
	OOMKiller bool
	// Timezone is an IANA name; nil is the time zone of the node.
	Timezone *string
	// Autostart false keeps the server offline after a restart of the node.
	Autostart bool
}

func (l Lifecycle) equal(m Lifecycle) bool {
	return l.Crash.equal(m.Crash) && l.OOMKiller == m.OOMKiller && equalPtr(l.Timezone, m.Timezone) && l.Autostart == m.Autostart
}

// DefaultLifecycle are the settings of a new server.
func DefaultLifecycle() Lifecycle { return Lifecycle{OOMKiller: true, Autostart: true} }

var timezonePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9][A-Za-z0-9_+-]*){0,2}$`)

// ValidTimezone reports whether tz has the form of an IANA time zone name. The
// node looks it up in its own list and never builds a path from it (S-12).
func ValidTimezone(tz string) bool {
	return len(tz) <= maxTimezoneBytes && timezonePattern.MatchString(tz)
}

// requireLifecycleSupport refuses a change from cur to next that node cannot
// carry out: a value that differs from what an older daemon does anyway needs
// NodeLink v1.13. A value that stays never blocks another change.
func requireLifecycleSupport(node infra.Node, cur, next Lifecycle) error {
	if node.SupportsLifecycleSettings() {
		return nil
	}
	needs := next.Timezone != nil && !equalPtr(cur.Timezone, next.Timezone) ||
		!next.Autostart && cur.Autostart ||
		ownDiffers(cur.Crash.LockSeconds, next.Crash.LockSeconds, infra.DefaultCrashLockSeconds) ||
		ownDiffers(cur.Crash.ExcerptLines, next.Crash.ExcerptLines, infra.DefaultCrashExcerptLines)
	if !needs {
		return nil
	}
	return errLifecycleOutdated()
}

func ownDiffers(cur, next *int32, legacy int32) bool {
	return next != nil && *next != legacy && !equalPtr(cur, next)
}

func errLifecycleOutdated() error {
	p := problem.New(apierrors.FeatureUnavailable, "A time zone, no start after a restart of the node, and another crash lock window or excerpt than 60 seconds and 2 lines require NodeLink "+
		infra.DeleteFilesContractVersion+" or later.")
	p.Reason = "node_outdated"
	return p
}

// lifecycleOf reads the lifecycle settings of a server.
func lifecycleOf(ctx context.Context, dbtx db.DBTX, serverID string) (Lifecycle, error) {
	l, _, _, err := runtimeOf(ctx, dbtx, serverID)
	if err != nil {
		return Lifecycle{}, dbErr("lifecycle settings", err)
	}
	return l, nil
}

// setLifecycle stores the lifecycle settings; the caller holds the server row
// and decides what the change needs (see UpdateDetails).
func setLifecycle(ctx context.Context, tx pgx.Tx, serverID string, l Lifecycle) error {
	// The two columns of SPEC-0014 D1 hold true for an inherited value. The mark
	// tells it from an own true, so that a row of an older panel, which has no
	// mark, follows the node.
	enabled, clean := l.Crash.Enabled, l.Crash.CleanExitIsCrash
	if err := store.New(tx).SetServerLifecycle(ctx, store.SetServerLifecycleParams{
		ID:                    serverID,
		CrashPolicyEnabled:    enabled == nil || *enabled,
		CrashEnabledOwn:       enabled != nil,
		CrashCleanExitIsCrash: clean == nil || *clean,
		CrashCleanExitOwn:     clean != nil,
		CrashLockSeconds:      l.Crash.LockSeconds,
		CrashExcerptLines:     l.Crash.ExcerptLines,
		OomKiller:             l.OOMKiller,
		Timezone:              l.Timezone,
		Autostart:             l.Autostart,
	}); err != nil {
		return dbErr("set lifecycle settings", err)
	}
	return nil
}
