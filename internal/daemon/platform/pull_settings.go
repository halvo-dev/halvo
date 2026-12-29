package platform

import (
	"slices"
	"strings"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// What a pull may reach (SPEC-0014 D78): three settings that the panel sends
// since NodeLink v1.13. A flag of the node wins over the panel, and with
// --no-remote-settings only the flags and their defaults count.
const (
	pullAllowlistField = "pull_private_allowlist"
	pullPlainHTTPField = "pull_plain_http"
	pullRedirectsField = "pull_max_redirects"
)

var pullFields = []string{pullAllowlistField, pullPlainHTTPField, pullRedirectsField}

func pullFlag(field string) string { return strings.ReplaceAll(field, "_", "-") }

// pullRules are the values in force.
type pullRules struct {
	allow     []safehttp.PrivateTarget
	plain     safehttp.PlainHTTP
	redirects int
}

// lockedPulls names the fields that keep the value of their flag.
func lockedPulls(c config.Config) []string {
	return slices.DeleteFunc(slices.Clone(pullFields), func(name string) bool {
		local, ok := c.Setting(pullFlag(name))
		return !c.NoRemoteSettings && (!ok || local.Source == config.SourceDefault)
	})
}

// pullRules returns the values in force with s, the stored settings of the
// panel.
func (r *remoteSettings) pullRules(s *daemonv1.NodeSettings) pullRules {
	out := pullRules{allow: r.local.PullPrivateAllowlist, plain: r.local.PullPlainHTTP, redirects: r.local.PullMaxRedirects}
	if !r.on() {
		return out
	}
	// A stored value was checked when it was applied; one that is invalid all
	// the same opens nothing.
	panel, _ := panelPullRules(s)
	locked := lockedPulls(r.local)
	if !slices.Contains(locked, pullAllowlistField) {
		out.allow = panel.allow
	}
	if !slices.Contains(locked, pullPlainHTTPField) {
		out.plain = panel.plain
	}
	if !slices.Contains(locked, pullRedirectsField) {
		out.redirects = panel.redirects
	}
	return out
}

// panelPullRules checks the values of the panel again. An invalid one is the
// default and named.
func panelPullRules(s *daemonv1.NodeSettings) (rules pullRules, invalid []string) {
	rules.redirects = safehttp.DefaultPullRedirects
	entries := s.GetPullPrivateAllowlist()
	bad := len(entries) > safehttp.MaxPrivateTargets
	for _, e := range entries[:min(len(entries), safehttp.MaxPrivateTargets)] {
		target, err := safehttp.ParsePrivateTarget(e.GetHost(), e.GetPorts())
		bad = bad || err != nil
		rules.allow = append(rules.allow, target)
	}
	if bad {
		rules.allow, invalid = nil, append(invalid, pullAllowlistField)
	}
	switch s.GetPullPlainHttp() {
	case daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_UNSPECIFIED:
	case daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_PRIVATE:
		rules.plain = safehttp.PlainHTTPPrivate
	case daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_ALL:
		rules.plain = safehttp.PlainHTTPAll
	default:
		invalid = append(invalid, pullPlainHTTPField)
	}
	if s != nil && s.PullMaxRedirects != nil {
		if n := s.GetPullMaxRedirects(); n <= safehttp.MaxRedirectsLimit {
			rules.redirects = int(n)
		} else {
			invalid = append(invalid, pullRedirectsField)
		}
	}
	return rules, invalid
}

// dropInvalidPulls clears the invalid values of the panel in s, so that they
// open nothing, and names them. One that the node has locked is not used.
func (r *remoteSettings) dropInvalidPulls(s *daemonv1.NodeSettings) []string {
	if !r.on() {
		return nil
	}
	_, invalid := panelPullRules(s)
	m, locked := s.ProtoReflect(), lockedPulls(r.local)
	var refused []string
	for _, name := range invalid {
		m.Clear(m.Descriptor().Fields().ByName(protoreflect.Name(name)))
		if !slices.Contains(locked, name) {
			refused = append(refused, name)
		}
	}
	return refused
}

// ignoredPulls names the values of the panel that a flag of this node replaces.
func (r *remoteSettings) ignoredPulls(s *daemonv1.NodeSettings) []string {
	if !r.on() {
		return nil
	}
	m := s.ProtoReflect()
	return slices.DeleteFunc(lockedPulls(r.local), func(name string) bool {
		return !m.Has(m.Descriptor().Fields().ByName(protoreflect.Name(name)))
	})
}
