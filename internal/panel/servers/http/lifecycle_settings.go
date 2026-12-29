package http

import (
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/servers"
)

// The lifecycle settings of a server (TASK-0535, SPEC-0017 D1, D2) in requests
// and answers.

// optionalBool reads an optional boolean member; null is a field error.
func optionalBool(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *bool {
	if _, present := obj[name]; !present {
		return nil
	}
	b := boolMember(f, prefix, obj, name)
	return &b
}

// optionalInt32 reads an optional integer member in lo..hi.
func optionalInt32(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, hi int64) *int32 {
	if _, present := obj[name]; !present {
		return nil
	}
	n, _ := f.Int(prefix, obj, name, 0, hi)
	v := int32(n) //nolint:gosec // 0..hi, at most 3600
	return &v
}

// parseCrashPolicy reads a CrashPolicy: enabled and clean_exit_is_crash are
// required, the two read-only values may only repeat the value in force, which
// the service checks.
func parseCrashPolicy(f *jsonbody.Fields, obj jsonbody.Object) *servers.CrashPolicyInput {
	c, ok := f.Object("", obj, "crash_policy")
	if !ok {
		return nil
	}
	const p = "/crash_policy"
	f.Only(p, c, "enabled", "clean_exit_is_crash", "lock_seconds", "excerpt_lines")
	return &servers.CrashPolicyInput{
		Enabled: boolMember(f, p, c, "enabled"), CleanExitIsCrash: boolMember(f, p, c, "clean_exit_is_crash"),
		LockSeconds:  optionalInt32(f, p, c, "lock_seconds", servers.MaxCrashLockSeconds),
		ExcerptLines: optionalInt32(f, p, c, "excerpt_lines", servers.MaxCrashExcerptLines),
	}
}

// parseCrashOverrides reads CrashPolicyOverrides: at least one member, null
// gives a value back to the node.
func parseCrashOverrides(f *jsonbody.Fields, obj jsonbody.Object) *servers.CrashOverridesUpdate {
	c, ok := f.Object("", obj, "crash_overrides")
	if !ok {
		return nil
	}
	const p = "/crash_overrides"
	f.Only(p, c, "enabled", "clean_exit_is_crash", "lock_seconds", "excerpt_lines")
	if len(c) == 0 {
		f.Add(p, apierrors.ValidationFailed)
	}
	flag := func(name string) (o servers.Override[bool]) {
		v, present := c[name]
		if o.Set = present; present && v != nil {
			o.Value = optionalBool(f, p, c, name)
		}
		return o
	}
	number := func(name string, hi int64) (o servers.Override[int32]) {
		v, present := c[name]
		if o.Set = present; present && v != nil {
			o.Value = optionalInt32(f, p, c, name, hi)
		}
		return o
	}
	return &servers.CrashOverridesUpdate{
		Enabled: flag("enabled"), CleanExitIsCrash: flag("clean_exit_is_crash"),
		LockSeconds: number("lock_seconds", servers.MaxCrashLockSeconds), ExcerptLines: number("excerpt_lines", servers.MaxCrashExcerptLines),
	}
}

// parseTimezone reads a ServerTimezone; null is the time zone of the node.
func parseTimezone(f *jsonbody.Fields, obj jsonbody.Object) servers.Override[string] {
	v, present := obj["timezone"]
	out := servers.Override[string]{Set: present}
	if v == nil {
		return out
	}
	if out.Value = optionalString(f, "", obj, "timezone"); out.Value != nil && !servers.ValidTimezone(*out.Value) {
		f.Add("/timezone", apierrors.ValidationFailed)
	}
	return out
}

func crashPolicyJSON(p servers.CrashPolicy) *openapi.CrashPolicy {
	lock, lines := int(p.LockSeconds), int(p.ExcerptLines)
	return &openapi.CrashPolicy{Enabled: p.Enabled, CleanExitIsCrash: p.CleanExitIsCrash, LockSeconds: &lock, ExcerptLines: &lines}
}

func crashSourcesJSON(o servers.CrashOverrides) *openapi.CrashPolicySources {
	source := func(own bool) openapi.CrashPolicySource {
		if own {
			return openapi.CrashPolicySourceServer
		}
		return openapi.CrashPolicySourceNode
	}
	return &openapi.CrashPolicySources{Enabled: source(o.Enabled != nil), CleanExitIsCrash: source(o.CleanExitIsCrash != nil),
		LockSeconds: source(o.LockSeconds != nil), ExcerptLines: source(o.ExcerptLines != nil)}
}

// serverDetailsResultJSON is ServerDetailsResult; the generated type leaves a
// null timezone out.
type serverDetailsResultJSON struct {
	openapi.ServerDetailsResult
	Timezone *string `json:"timezone"`
}

func detailsResultJSON(res servers.DetailsResult) serverDetailsResultJSON {
	l := res.Lifecycle
	return serverDetailsResultJSON{Timezone: l.Timezone, ServerDetailsResult: openapi.ServerDetailsResult{
		Id: res.ID, Name: res.Name, Description: res.Description, ExternalId: res.ExternalID, OwnerId: res.OwnerID,
		CrashPolicy: crashPolicyJSON(res.CrashPolicy), CrashPolicySources: crashSourcesJSON(l.Crash),
		OomKiller: &l.OOMKiller, Autostart: &l.Autostart,
	}}
}
