// Package activity builds the node activity events of SPEC-0008 (D9, D10,
// D39, D53, D54, D59): typed ActivityEvent messages for SFTP and File API
// operations, WebSocket console commands and crashes, with path samples
// selected by the canonical encoded size of the properties. No event carries
// console or log text: the catalog has no property that could hold it.
package activity

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	gen "github.com/halvo/halvo/gen/activity"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Bounds of § Catalog properties and D53.
const (
	MaxPathBytes = 512 // each sample path, truncated at a UTF-8 boundary
	MaxSamples   = 20  // list(20, 512)
)

// Crash exit reasons (§ Catalog properties, server:crashed).
const (
	ExitExited       = "exited"
	ExitOOMKilled    = "oom_killed"
	ExitKilled       = "killed"
	ExitRuntimeError = "runtime_error"

	// server:crashed restart_decision values (SPEC-0014 D63).
	DecisionRestarted      = "restarted"
	DecisionCrashLocked    = "crash_locked"
	DecisionPolicyDisabled = "policy_disabled"
)

// SourceWebsocket is the only console source a node reports (D9).
const SourceWebsocket = "websocket"

// Clean makes s a storable string (D53, D59): invalid UTF-8 and U+0000 are
// replaced by U+FFFD before anything is measured or encoded.
func Clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "�")
	}
	return s
}

// Truncate cuts a valid UTF-8 string to at most n bytes at a rune boundary.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Sample is one candidate sample path: cleaned and truncated to MaxPathBytes.
func Sample(p string) string { return Truncate(Clean(p), MaxPathBytes) }

// PathProperties are the properties of the path events (server:sftp.* and
// server:file.*): file_count, the selected sample paths and samples_truncated.
type PathProperties struct {
	FileCount        int64
	Paths            []string
	SamplesTruncated bool
}

func (p PathProperties) values() map[string]any {
	paths := p.Paths
	if paths == nil {
		paths = []string{} // an empty list, never null
	}
	return map[string]any{"file_count": p.FileCount, "paths": paths, "samples_truncated": p.SamplesTruncated}
}

func canonicalSize(v map[string]any) int {
	b, err := gen.CanonicalJSON(v)
	if err != nil {
		return gen.MaxPropertiesBytes + 1
	}
	return len(b)
}

// SelectSamples is the D53 sample selection: candidates in arrival order,
// each cleaned and truncated to MaxPathBytes, are added only while the
// canonical properties stay within gen.MaxPropertiesBytes; the first path
// that does not fit and every later one count only in fileCount and set
// samples_truncated. fileCount is the number of affected files; it is never
// below the number of candidates.
func SelectSamples(fileCount int64, candidates []string) PathProperties {
	fileCount = max(fileCount, int64(len(candidates)))
	out := PathProperties{FileCount: fileCount, Paths: []string{}}
	for i, c := range candidates {
		if i >= MaxSamples {
			break
		}
		next := append(slices.Clip(out.Paths), Sample(c))
		// Measured with the final flag: more files than selected samples
		// means samples_truncated.
		trial := PathProperties{FileCount: fileCount, Paths: next, SamplesTruncated: int64(len(next)) < fileCount}
		if canonicalSize(trial.values()) > gen.MaxPropertiesBytes {
			break
		}
		out.Paths = next
	}
	out.SamplesTruncated = int64(len(out.Paths)) < fileCount
	return out
}

// pathEvents are the node-allowed path events.
var pathEvents = map[gen.Name]bool{
	gen.ServerSftpWrite: true, gen.ServerSftpCreate: true, gen.ServerSftpRename: true, gen.ServerSftpDelete: true,
	gen.ServerFileWrite: true, gen.ServerFileRename: true, gen.ServerFileDelete: true, gen.ServerFileCreateDirectory: true,
	gen.ServerFileChmod: true, gen.ServerFileCompress: true, gen.ServerFileDecompress: true, gen.ServerFileDownload: true,
}

var errNotPathEvent = errors.New("activity: not a path event")

// IsPathEvent reports whether name is an SFTP or File API path event.
func IsPathEvent(name gen.Name) bool { return pathEvents[name] }

// Meta is the envelope of one node event.
type Meta struct {
	ServerID   string
	UserID     string // empty for system events (crashes)
	IP         string // the client address, empty if none
	OccurredAt time.Time
}

// ClientIP is the event IP of a remote address ("host:port" or a bare
// address): unmapped, without zone; empty when it cannot be parsed.
func ClientIP(remote string) string {
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	return a.Unmap().WithZone("").String()
}

// PathEvent builds a path event from the affected file count and the
// candidate sample paths (arrival order).
func PathEvent(name gen.Name, m Meta, fileCount int64, candidates []string) (*daemonv1.ActivityEvent, error) {
	if !IsPathEvent(name) {
		return nil, errNotPathEvent
	}
	p := SelectSamples(fileCount, candidates)
	return build(name, m, uint32(min(p.FileCount, int64(^uint32(0)))), []*daemonv1.ActivityProperty{ //nolint:gosec // clamped
		{Key: "file_count", Value: &daemonv1.ActivityProperty_I{I: p.FileCount}},
		{Key: "paths", Value: &daemonv1.ActivityProperty_List{List: &daemonv1.StringList{Values: p.Paths}}},
		{Key: "samples_truncated", Value: &daemonv1.ActivityProperty_B{B: p.SamplesTruncated}},
	})
}

// ConsoleCommand builds server:console.command for one WebSocket command
// line: only its byte length and the source (D39). The line itself is never
// an argument here, so it cannot reach an event.
func ConsoleCommand(m Meta, length int) (*daemonv1.ActivityEvent, error) {
	return build(gen.ServerConsoleCommand, m, 1, []*daemonv1.ActivityProperty{
		{Key: "length", Value: &daemonv1.ActivityProperty_I{I: int64(max(length, 0))}},
		{Key: "source", Value: &daemonv1.ActivityProperty_S{S: SourceWebsocket}},
	})
}

// Crashed builds server:crashed: exit code, exit reason and the number of
// buffered console lines, never their text (D39, D54).
func Crashed(m Meta, exitCode int32, reason string, bufferedLines int, decision string) (*daemonv1.ActivityEvent, error) {
	props := []*daemonv1.ActivityProperty{
		{Key: "buffered_line_count", Value: &daemonv1.ActivityProperty_I{I: int64(max(bufferedLines, 0))}},
		{Key: "exit_code", Value: &daemonv1.ActivityProperty_I{I: int64(exitCode)}},
		{Key: "exit_reason", Value: &daemonv1.ActivityProperty_S{S: reason}},
	}
	// SPEC-0014 D63: the daemon's restart decision; optional (omitted when
	// empty), so the event stays valid for a decision-less caller.
	if decision != "" {
		props = append(props, &daemonv1.ActivityProperty{Key: "restart_decision", Value: &daemonv1.ActivityProperty_S{S: decision}})
	}
	return build(gen.ServerCrashed, m, 1, props)
}

// NodeEvent reports the node events without a server (node:maintenance.*,
// SPEC-0014 D64; node:runtime_vulnerable, SPEC-0012 D54).
func NodeEvent(name gen.Name) bool {
	return strings.HasPrefix(string(name), "node:maintenance.") || name == gen.NodeRuntimeVulnerable
}

// RuntimeVulnerable builds node:runtime_vulnerable (SPEC-0012 D54): the
// advisory IDs the node's runtime versions now match (empty once fixed),
// at most 20 listed, and their count.
func RuntimeVulnerable(at time.Time, ids []string) (*daemonv1.ActivityEvent, error) {
	listed := ids[:min(len(ids), 20)]
	return build(gen.NodeRuntimeVulnerable, Meta{OccurredAt: at}, 1, []*daemonv1.ActivityProperty{
		{Key: "advisories", Value: &daemonv1.ActivityProperty_List{List: &daemonv1.StringList{Values: listed}}},
		{Key: "advisory_count", Value: &daemonv1.ActivityProperty_I{I: int64(len(ids))}},
	})
}

// ImagePrune builds node:maintenance.image-prune (counts only).
func ImagePrune(at time.Time, removed, reclaimed int64, dryRun bool) (*daemonv1.ActivityEvent, error) {
	return build(gen.NodeMaintenanceImagePrune, Meta{OccurredAt: at}, 1, []*daemonv1.ActivityProperty{
		{Key: "bytes_reclaimed", Value: &daemonv1.ActivityProperty_I{I: max(reclaimed, 0)}},
		{Key: "dry_run", Value: &daemonv1.ActivityProperty_B{B: dryRun}},
		{Key: "images_removed", Value: &daemonv1.ActivityProperty_I{I: max(removed, 0)}},
	})
}

// Cleanup builds node:maintenance.cleanup (counts only).
func Cleanup(at time.Time, installContainers, journals, tempFiles int64) (*daemonv1.ActivityEvent, error) {
	return build(gen.NodeMaintenanceCleanup, Meta{OccurredAt: at}, 1, []*daemonv1.ActivityProperty{
		{Key: "install_containers", Value: &daemonv1.ActivityProperty_I{I: max(installContainers, 0)}},
		{Key: "journals", Value: &daemonv1.ActivityProperty_I{I: max(journals, 0)}},
		{Key: "temp_files", Value: &daemonv1.ActivityProperty_I{I: max(tempFiles, 0)}},
	})
}

// build assembles the event with its properties sorted by key and checks it
// against the catalog and the D53 budgets exactly as the panel will.
func build(name gen.Name, m Meta, count uint32, props []*daemonv1.ActivityProperty) (*daemonv1.ActivityEvent, error) {
	slices.SortFunc(props, func(a, b *daemonv1.ActivityProperty) int { return strings.Compare(a.GetKey(), b.GetKey()) })
	if m.OccurredAt.IsZero() {
		m.OccurredAt = time.Now()
	}
	ev := &daemonv1.ActivityEvent{
		Event: string(name), ServerId: m.ServerID, UserId: m.UserID, Ip: m.IP,
		OccurredAt: timestamppb.New(m.OccurredAt.UTC().Truncate(time.Microsecond)),
		Count:      count, Properties: props,
	}
	if err := Check(ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// Values decodes the typed properties of an event into the catalog object.
func Values(ev *daemonv1.ActivityEvent) (map[string]any, error) {
	values := make(map[string]any, len(ev.GetProperties()))
	for _, p := range ev.GetProperties() {
		if _, dup := values[p.GetKey()]; dup {
			return nil, fmt.Errorf("activity: duplicate property")
		}
		switch v := p.GetValue().(type) {
		case *daemonv1.ActivityProperty_S:
			values[p.GetKey()] = v.S
		case *daemonv1.ActivityProperty_I:
			values[p.GetKey()] = v.I
		case *daemonv1.ActivityProperty_B:
			values[p.GetKey()] = v.B
		case *daemonv1.ActivityProperty_List:
			list := v.List.GetValues()
			if list == nil {
				list = []string{}
			}
			values[p.GetKey()] = list
		default:
			return nil, fmt.Errorf("activity: unset property value")
		}
	}
	return values, nil
}

// Check is the daemon's admission check of one event: a node-allowed catalog
// event (console only with source websocket, D9), exact catalog properties
// within the D53 properties budget, valid IDs and at most gen.MaxEventBytes
// on the wire.
func Check(ev *daemonv1.ActivityEvent) error {
	name := gen.Name(ev.GetEvent())
	d, ok := gen.Describe(name)
	if !ok || !d.NodeAllowed || d.TestOnly {
		return fmt.Errorf("activity: not a node event")
	}
	values, err := Values(ev)
	if err != nil {
		return err
	}
	if err = gen.ValidateProperties(name, values); err != nil {
		return err
	}
	if name == gen.ServerConsoleCommand && values["source"] != SourceWebsocket {
		return fmt.Errorf("activity: node console events carry source websocket")
	}
	serverOK := ids.Valid(ids.Server, ev.GetServerId())
	if NodeEvent(name) {
		// SPEC-0014 D64: node:maintenance.* carry neither a server nor a
		// user; the panel binds them to the asserted node.
		serverOK = ev.GetServerId() == "" && ev.GetUserId() == ""
	}
	if !serverOK || (ev.GetUserId() != "" && !ids.Valid(ids.User, ev.GetUserId())) ||
		ev.GetOccurredAt() == nil || ev.GetOccurredAt().CheckValid() != nil || len(ev.GetIp()) > gen.MaxIPBytes {
		return fmt.Errorf("activity: invalid envelope")
	}
	if !gen.WithinEventBudget(proto.Size(ev)) {
		return fmt.Errorf("activity: event budget exceeded")
	}
	return nil
}
