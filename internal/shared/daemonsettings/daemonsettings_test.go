package daemonsettings_test

import (
	"encoding/json"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/daemonsettings/daemonsettingstest"
)

func parse(t *testing.T, raw string) daemonsettings.Settings {
	t.Helper()
	var s daemonsettings.Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Task: TASK-0539 AC-01
func TestVectors(t *testing.T) {
	refused, accepted := map[string]bool{}, map[string]bool{}
	for _, v := range daemonsettingstest.Vectors(t) {
		s := parse(t, string(v.Settings))
		if got := s.Invalid(); !slices.Equal(got, v.Invalid) {
			t.Errorf("%s: refused %v, want %v", v.Name, got, v.Invalid)
		}
		for _, name := range v.Invalid {
			refused[name] = true
		}
		if len(v.Invalid) == 0 {
			for _, name := range s.Changed(daemonsettings.Settings{}) {
				accepted[name] = true
			}
		}
	}
	for _, name := range daemonsettings.Fields() {
		if !accepted[name] || !refused[name] && name != daemonsettings.CPUBurst {
			t.Errorf("no vector accepts and one refuses %s", name)
		}
	}
}

// The names are those of the message, and every field reaches the node.
//
// Task: TASK-0539 AC-01
func TestFieldsAreTheContract(t *testing.T) {
	message := (&daemonv1.DaemonSettings{}).ProtoReflect().Descriptor().Fields()
	var names []string
	for i := range message.Len() {
		names = append(names, string(message.Get(i).Name()))
	}
	if !slices.Equal(names, daemonsettings.Fields()) {
		t.Fatalf("fields %v, the message has %v", daemonsettings.Fields(), names)
	}
	s := parse(t, `{"listen":":9443","sftp_listen":"","log_level":"warn","log_max_size_mib":20,"log_max_file":4,"installer_memory_mib":2048,
"timezone":"UTC","cpu_burst":false,"disk_check_interval_seconds":30,"search_skip":[],"pull_timeout_seconds":120,"pull_max_bytes":1099511627776,
"trusted_proxies":["10.0.0.0/8"],"edge":"cloudflare","extra_origins":["https://games.example.com"]}`)
	want := &daemonv1.DaemonSettings{
		Listen: new(":9443"), SftpListen: new(""), LogLevel: daemonv1.DaemonLogLevel_DAEMON_LOG_LEVEL_WARN, LogMaxSizeMib: new(uint32(20)),
		LogMaxFile: new(uint32(4)), InstallerMemoryMib: new(uint32(2048)), Timezone: new("UTC"), CpuBurst: new(false),
		DiskCheckIntervalSeconds: new(uint32(30)), SearchSkip: &daemonv1.DaemonSearchSkip{}, PullTimeoutSeconds: new(uint32(120)),
		PullMaxBytes: new(uint64(1 << 40)), TrustedProxies: []string{"10.0.0.0/8"}, Edge: daemonv1.DaemonEdge_DAEMON_EDGE_CLOUDFLARE,
		ExtraOrigins: []string{"https://games.example.com"},
	}
	if got := s.Proto(); !proto.Equal(got, want) {
		t.Errorf("message %v, want %v", got, want)
	}
	if got := s.Changed(daemonsettings.Settings{}); !slices.Equal(got, names) {
		t.Errorf("changed %v, want every field", got)
	}
	if got := (daemonsettings.Settings{}).Proto(); got != nil {
		t.Errorf("no values became %v", got)
	}
}

// Task: TASK-0539 AC-01
func TestWithReplacesOnlyTheNamedFields(t *testing.T) {
	old := parse(t, `{"listen":":9443","timezone":"UTC","search_skip":["logs"]}`)
	next := old.Merge(parse(t, `{"timezone":"Europe/Berlin","edge":"cloudflare"}`), []string{"timezone", "listen"})
	want := parse(t, `{"timezone":"Europe/Berlin","search_skip":["logs"]}`)
	if changed := next.Changed(want); changed != nil {
		t.Fatalf("%v differ", changed)
	}
	if got := next.Changed(old); !slices.Equal(got, []string{"listen", "timezone"}) {
		t.Errorf("changed %v", got)
	}
	if *old.Timezone != "UTC" || old.Listen == nil {
		t.Error("With changed its receiver")
	}
}

// What the panel accepts arrives on the node unchanged, and what the message
// can carry besides that stays invalid.
//
// Task: TASK-0582 AC-01
func TestFromProtoIsTheWayBack(t *testing.T) {
	for _, v := range daemonsettingstest.Vectors(t) {
		if len(v.Invalid) > 0 {
			continue
		}
		s := parse(t, string(v.Settings))
		// The message has no difference between an empty list and none, or
		// between the edge "none" and none.
		for _, list := range []**[]string{&s.TrustedProxies, &s.ExtraOrigins} {
			if *list != nil && len(**list) == 0 {
				*list = nil
			}
		}
		if s.Edge != nil && *s.Edge == daemonsettings.EdgeNone {
			s.Edge = nil
		}
		if changed := daemonsettings.FromProto(s.Proto()).Changed(s); changed != nil {
			t.Errorf("%s: %v changed on the way", v.Name, changed)
		}
	}
	if s := daemonsettings.FromProto(nil); !s.IsZero() {
		t.Errorf("no message became %+v", s)
	}
	for name, p := range map[string]*daemonv1.DaemonSettings{
		"log_level":      {LogLevel: 99},
		"edge":           {Edge: 99},
		"pull_max_bytes": {PullMaxBytes: new(uint64(1 << 63))},
		"log_max_file":   {LogMaxFile: new(uint32(1 << 31))},
	} {
		if got := daemonsettings.FromProto(p).Invalid(); !slices.Equal(got, []string{name}) {
			t.Errorf("%s: refused %v", name, got)
		}
	}
}

// The origins of a node are https only; the panel's compat.cors_origins takes
// http too, with the same rules (SPEC-0016 D37).
//
// Task: TASK-0614 AC-05
func TestExactOrigin(t *testing.T) {
	for s, want := range map[string]struct{ https, either bool }{
		"https://games.example.com":      {true, true},
		"https://games.example.com:8443": {true, true},
		"https://games.example.com:80":   {true, true},
		"https://games.example.com:443":  {false, false},
		"https://192.0.2.1":              {true, true},
		"https://[2001:db8::1]:8443":     {true, true},
		"http://games.example.com":       {false, true},
		"http://games.example.com:443":   {false, true},
		"http://games.example.com:80":    {false, false},
		"http://localhost:3000":          {false, true},
		"http://[2001:db8::1]":           {false, true},
		"http://[2001:DB8::1]":           {false, false},
		"http://":                        {false, false},
		"https://":                       {false, false},
		"http://https://a.example.com":   {false, false},
		"HTTP://games.example.com":       {false, false},
		"http://games.example.com/":      {false, false},
		"http://*.example.com":           {false, false},
		"http://games.example.com:0":     {false, false},
		"http://games.example.com:65536": {false, false},
		"http://games.example.com:":      {false, false},
		"null":                           {false, false},
		"*":                              {false, false},
		"":                               {false, false},
	} {
		if https, either := daemonsettings.ExactOrigin(s, false), daemonsettings.ExactOrigin(s, true); https != want.https || either != want.either {
			t.Errorf("%q: %v with https only and %v with http, want %+v", s, https, either, want)
		}
	}
}
