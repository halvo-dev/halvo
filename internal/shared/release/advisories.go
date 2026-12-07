package release

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The runtime advisory list (SPEC-0012 D54, S-14, ADR-0030):
// advisories/runtime.json with its .sigs document, signed like the channel
// index with the built-in release keys. halvod matches the node's Docker,
// containerd, runc and kernel versions against it and only warns.

const (
	// MaxAdvisoriesBytes bounds advisories/runtime.json.
	MaxAdvisoriesBytes = 64 << 10
	// MaxAdvisories bounds the advisories of one list.
	MaxAdvisories = 256
	// MaxAdvisoryConditions bounds the conditions of one advisory.
	MaxAdvisoryConditions = 4
	// MaxAdvisoryRanges bounds the version ranges of one condition.
	MaxAdvisoryRanges = 8
	// MaxAdvisoriesValidity bounds expires_at − issued_at.
	MaxAdvisoriesValidity = 30 * 24 * time.Hour
	// AdvisoriesPath is the list's path below a release URL.
	AdvisoriesPath = "advisories/runtime.json"
)

// Runtime components an advisory condition can name.
const (
	ComponentDocker     = "docker"
	ComponentContainerd = "containerd"
	ComponentRunc       = "runc"
	ComponentKernel     = "kernel"
)

// Components lists the runtime components in report order.
var Components = []string{ComponentDocker, ComponentContainerd, ComponentRunc, ComponentKernel}

// Advisory severities.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

var severities = []string{SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical}

// Errors of VerifyRuntimeAdvisories besides the shared signature, size and
// schema errors.
var (
	// ErrAdvisoriesFromFuture: issued_at lies more than MaxIndexClockSkew
	// after the local clock.
	ErrAdvisoriesFromFuture = errors.New("release: advisory list issued in the future")
	// ErrAdvisoriesRollback: the list is older than the last accepted one.
	ErrAdvisoriesRollback = errors.New("release: advisory list older than the last accepted one")
)

// RuntimeAdvisories is advisories/runtime.json (SPEC-0012 D54).
type RuntimeAdvisories struct {
	Schema     int               `json:"schema"`
	IssuedAt   time.Time         `json:"issued_at"`
	ExpiresAt  time.Time         `json:"expires_at"`
	Advisories []RuntimeAdvisory `json:"advisories"`
}

// RuntimeAdvisory is one known vulnerability. It matches when every
// condition matches; updating any one matched component to the fixed
// version of its range clears it.
type RuntimeAdvisory struct {
	ID         string              `json:"id"`
	Severity   string              `json:"severity"`
	Conditions []AdvisoryCondition `json:"conditions"`
}

// AdvisoryCondition names a component and its affected version ranges.
type AdvisoryCondition struct {
	Component string         `json:"component"`
	Ranges    []VersionRange `json:"ranges"`
}

// VersionRange is introduced ≤ v < fixed; an empty Introduced means every
// version below Fixed.
type VersionRange struct {
	Introduced string `json:"introduced,omitempty"`
	Fixed      string `json:"fixed"`
}

var advisoryID = regexp.MustCompile(`^(CVE-[0-9]{4}-[0-9]{4,7}|GHSA(-[23456789cfghjmpqrvwx]{4}){3})$`)

// ParseRuntimeAdvisories parses and validates an advisory list without
// checking any signature or date. Use Verifier.VerifyRuntimeAdvisories for
// untrusted input.
func ParseRuntimeAdvisories(data []byte) (*RuntimeAdvisories, error) {
	var l RuntimeAdvisories
	if err := decodeStrict(data, MaxAdvisoriesBytes, &l); err != nil {
		return nil, err
	}
	if err := l.validate(); err != nil {
		return nil, err
	}
	return &l, nil
}

func (l *RuntimeAdvisories) validate() error {
	if l.Schema != 1 {
		return ErrUnsupportedSchema
	}
	if l.IssuedAt.IsZero() || l.ExpiresAt.IsZero() {
		return malformed("issued_at and expires_at are required")
	}
	if !l.ExpiresAt.After(l.IssuedAt) {
		return malformed("expires_at must be after issued_at")
	}
	if l.ExpiresAt.Sub(l.IssuedAt) > MaxAdvisoriesValidity {
		return malformed("advisory list validity exceeds 30 days")
	}
	if l.Advisories == nil {
		return malformed("advisories is required")
	}
	if len(l.Advisories) > MaxAdvisories {
		return tooLarge("more than %d advisories", MaxAdvisories)
	}
	seen := make(map[string]struct{}, len(l.Advisories))
	for i, a := range l.Advisories {
		if !advisoryID.MatchString(a.ID) {
			return malformed("advisory %d: id must be a CVE or GHSA identifier", i)
		}
		if _, dup := seen[a.ID]; dup {
			return malformed("advisory %d: duplicate id", i)
		}
		seen[a.ID] = struct{}{}
		if !slices.Contains(severities, a.Severity) {
			return malformed("advisory %d: severity must be low, medium, high or critical", i)
		}
		if len(a.Conditions) < 1 || len(a.Conditions) > MaxAdvisoryConditions {
			return malformed("advisory %d: 1 to %d conditions", i, MaxAdvisoryConditions)
		}
		components := map[string]bool{}
		for j, c := range a.Conditions {
			if !slices.Contains(Components, c.Component) {
				return malformed("advisory %d condition %d: unknown component", i, j)
			}
			if components[c.Component] {
				return malformed("advisory %d condition %d: duplicate component", i, j)
			}
			components[c.Component] = true
			if len(c.Ranges) < 1 || len(c.Ranges) > MaxAdvisoryRanges {
				return malformed("advisory %d condition %d: 1 to %d ranges", i, j, MaxAdvisoryRanges)
			}
			for k, r := range c.Ranges {
				if err := r.validate(); err != nil {
					return fmt.Errorf("advisory %d condition %d range %d: %w", i, j, k, err)
				}
			}
		}
	}
	return nil
}

func (r VersionRange) validate() error {
	fixed, err := parseListVersion(r.Fixed)
	if err != nil {
		return err
	}
	if r.Introduced == "" {
		return nil
	}
	introduced, err := parseListVersion(r.Introduced)
	if err != nil {
		return err
	}
	if introduced.Compare(fixed) >= 0 {
		return malformed("introduced must be below fixed")
	}
	return nil
}

// RuntimeVersion is a runtime component version compared on its numeric
// X.Y.Z (SPEC-0012 D54): an upstream pre-release (-rc, -beta, -alpha) sorts
// below its release, and a distro suffix ("-87-generic", "-0ubuntu1~24.04")
// is ignored, so a distro backport can look affected (documented residual).
type RuntimeVersion struct {
	nums    [3]uint64
	pre     bool
	preRank int // alpha 0, beta 1, rc 2
	preNum  uint64
}

var preKinds = []string{"alpha", "beta", "rc"}

// ParseRuntimeVersion parses an installed component version: an optional
// leading "v", one to three dot-separated numbers and an optional suffix.
func ParseRuntimeVersion(s string) (RuntimeVersion, error) {
	v, rest, err := parseRuntimeCore(s)
	if err != nil {
		return v, err
	}
	// Strip build/distribution metadata only after the upstream token. A
	// recognized but malformed prerelease must never become a final release.
	upstream := rest
	if len(rest) > 0 && (rest[0] == '-' || rest[0] == '~') {
		for _, kind := range preKinds {
			if strings.HasPrefix(strings.ToLower(rest[1:]), kind) {
				if i := strings.IndexAny(rest[1:], "+-~"); i >= 0 {
					upstream = rest[:i+1]
				}
				var ok bool
				v.pre, v.preRank, v.preNum, ok = parsePre(upstream)
				if !ok {
					return v, malformed("invalid upstream prerelease")
				}
				break
			}
		}
	}
	return v, nil
}

// parseListVersion parses a version of the list itself: X.Y.Z with at most
// an upstream pre-release, no distro suffix.
func parseListVersion(s string) (RuntimeVersion, error) {
	v, rest, err := parseRuntimeCore(s)
	if err != nil {
		return v, err
	}
	if rest == "" {
		return v, nil
	}
	var ok bool
	v.pre, v.preRank, v.preNum, ok = parsePre(rest)
	if !ok || !v.pre {
		return v, malformed("list version %q must be X.Y.Z with an optional -alpha, -beta or -rc", s)
	}
	return v, nil
}

func parseRuntimeCore(s string) (RuntimeVersion, string, error) {
	var v RuntimeVersion
	if len(s) == 0 || len(s) > maxVersionBytes {
		return v, "", malformed("version has a bad length")
	}
	for i := range len(s) {
		if s[i] < '!' || s[i] > '~' {
			return v, "", malformed("version must contain printable ASCII without whitespace")
		}
	}
	s = strings.TrimPrefix(s, "v")
	i, part := 0, 0
	for part < 3 {
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start || i-start > 9 {
			if part == 0 {
				return v, "", malformed("version %q does not start with a number", s)
			}
			break
		}
		n, _ := strconv.ParseUint(s[start:i], 10, 64)
		v.nums[part] = n
		part++
		if part == 3 || i+1 >= len(s) || s[i] != '.' || s[i+1] < '0' || s[i+1] > '9' {
			break
		}
		i++
	}
	return v, s[i:], nil
}

// parsePre reads an upstream pre-release suffix: "-rc.3", "-rc3", "~rc1",
// "-beta.1". ok is false unless rest is a complete upstream token; the
// installed-version parser strips subsequent build/distro metadata first.
func parsePre(rest string) (pre bool, rank int, num uint64, ok bool) {
	if rest == "" {
		return false, 0, 0, true
	}
	if rest[0] != '-' && rest[0] != '~' {
		return false, 0, 0, false
	}
	body := strings.ToLower(rest[1:])
	for r, kind := range preKinds {
		tail, found := strings.CutPrefix(body, kind)
		if !found {
			continue
		}
		if tail == "." {
			return false, 0, 0, false
		}
		tail = strings.TrimPrefix(tail, ".")
		if tail == "" {
			return true, r, 0, true
		}
		n, err := strconv.ParseUint(tail, 10, 32)
		if err != nil {
			return false, 0, 0, false
		}
		return true, r, n, true
	}
	return false, 0, 0, false
}

// Compare returns -1, 0 or +1.
func (v RuntimeVersion) Compare(o RuntimeVersion) int {
	for i := range v.nums {
		if c := cmpUint(v.nums[i], o.nums[i]); c != 0 {
			return c
		}
	}
	switch {
	case v.pre && !o.pre:
		return -1
	case !v.pre && o.pre:
		return 1
	case !v.pre:
		return 0
	}
	if v.preRank != o.preRank {
		return cmpUint(uint64(v.preRank), uint64(o.preRank)) //nolint:gosec // rank 0–2
	}
	return cmpUint(v.preNum, o.preNum)
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// AdvisoryMatch is one advisory the installed versions match.
type AdvisoryMatch struct {
	ID       string           `json:"id"`
	Severity string           `json:"severity"`
	Matches  []ComponentMatch `json:"matches"`
}

// ComponentMatch is one matched condition: the installed version and the
// fixed version of the range it falls in.
type ComponentMatch struct {
	Component string `json:"component"`
	Installed string `json:"installed"`
	Fixed     string `json:"fixed"`
}

// Match returns the advisories that installed (component → version)
// matches, in list order. A component with no or an unparseable version
// matches no condition.
func (l *RuntimeAdvisories) Match(installed map[string]string) []AdvisoryMatch {
	var out []AdvisoryMatch
	for _, a := range l.Advisories {
		m := AdvisoryMatch{ID: a.ID, Severity: a.Severity}
		for _, c := range a.Conditions {
			fixed, ok := c.match(installed[c.Component])
			if !ok {
				m.Matches = nil
				break
			}
			m.Matches = append(m.Matches, ComponentMatch{Component: c.Component, Installed: installed[c.Component], Fixed: fixed})
		}
		if len(m.Matches) > 0 {
			out = append(out, m)
		}
	}
	return out
}

func (c AdvisoryCondition) match(installed string) (string, bool) {
	if installed == "" {
		return "", false
	}
	v, err := ParseRuntimeVersion(installed)
	if err != nil {
		return "", false
	}
	for _, r := range c.Ranges {
		fixed, err := parseListVersion(r.Fixed)
		if err != nil || v.Compare(fixed) >= 0 {
			continue
		}
		if r.Introduced != "" {
			introduced, err := parseListVersion(r.Introduced)
			if err != nil || v.Compare(introduced) < 0 {
				continue
			}
		}
		return r.Fixed, true
	}
	return "", false
}

// VerifiedAdvisories is an advisory list that passed
// VerifyRuntimeAdvisories.
type VerifiedAdvisories struct {
	list     RuntimeAdvisories
	keyID    KeyID
	outdated bool
}

// List returns a copy of the verified list.
func (va *VerifiedAdvisories) List() RuntimeAdvisories {
	c := va.list
	c.Advisories = slices.Clone(va.list.Advisories)
	return c
}

// KeyID returns the ID of the key whose signature was accepted.
func (va *VerifiedAdvisories) KeyID() KeyID { return va.keyID }

// Outdated reports that the list had passed expires_at when it was
// verified; an outdated list is still matched (SPEC-0012 D54).
func (va *VerifiedAdvisories) Outdated() bool { return va.outdated }

// IssuedAt is the list's issued_at.
func (va *VerifiedAdvisories) IssuedAt() time.Time { return va.list.IssuedAt }

// Match matches the verified list (RuntimeAdvisories.Match).
func (va *VerifiedAdvisories) Match(installed map[string]string) []AdvisoryMatch {
	return va.list.Match(installed)
}

// VerifyRuntimeAdvisories verifies advisories/runtime.json and its .sigs
// document (SPEC-0012 D54): size and signature before parsing, schema and
// bounds, issued_at at most MaxIndexClockSkew after the local clock and not
// older than lastIssuedAt (the last accepted list; zero before the first).
// An expired list is accepted and marked Outdated.
func (v *Verifier) VerifyRuntimeAdvisories(data, sigs []byte, lastIssuedAt time.Time) (*VerifiedAdvisories, error) {
	if len(data) > MaxAdvisoriesBytes {
		return nil, tooLarge("advisory list exceeds %d bytes", MaxAdvisoriesBytes)
	}
	keyID, err := v.checkSigned(data, sigs)
	if err != nil {
		return nil, err
	}
	l, err := ParseRuntimeAdvisories(data)
	if err != nil {
		return nil, err
	}
	now := v.now()
	if l.IssuedAt.After(now.Add(MaxIndexClockSkew)) {
		return nil, fmt.Errorf("%w: issued %s, local clock %s", ErrAdvisoriesFromFuture,
			l.IssuedAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if l.IssuedAt.Before(lastIssuedAt) {
		return nil, fmt.Errorf("%w: issued %s, last accepted %s", ErrAdvisoriesRollback,
			l.IssuedAt.UTC().Format(time.RFC3339), lastIssuedAt.UTC().Format(time.RFC3339))
	}
	return &VerifiedAdvisories{list: *l, keyID: keyID, outdated: !now.Before(l.ExpiresAt)}, nil
}
