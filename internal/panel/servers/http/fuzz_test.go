package http_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

var createSeeds = []string{
	`{"name":"a","node_id":"node_01m834d12we2e8b2v8d8353hcz","egg":"halvo-test-server","limits":{"memory_mib":128,"cpu_percent":10,"disk_mib":256}}`,
	`{"name":"a","node_id":"x","egg":"y","limits":{"memory_mib":1e9,"cpu_percent":-1,"disk_mib":"1"}}`,
	`{"limits":{"memory_mib":128,"memory_mib":129}}`,
	`{"limits":null,"owner_id":null}`,
	`{"name":"` + strings.Repeat("ä", 65) + `"}`,
	`{"action":"start"}`, `{"action":"reboot"}`, `{"action":["start"]}`,
	// SPEC-0004 bodies (create with cpu/jvm/unlimited, ServerResourcesUpdate).
	`{"name":"a","node_id":"node_01m834d12we2e8b2v8d8353hcz","egg":"halvo-test-server","limits":{"memory_mib":1024,"cpu_percent":200,"disk_mib":256,"unlimited":{"disk":true,"cpu":false}},"cpu":{"mode":"dedicated","dedicated_cores":2},"jvm":{"mode":"profile","profile":"zgc","extra_flags":["-Dx=1"]},"confirm_unlimited_cpu_contention":true}`,
	`{"expected_generation":1,"limits":null,"cpu":{"mode":"shared","dedicated_cores":null},"jvm":null,"confirm_unlimited_cpu_contention":false}`,
	`{"expected_generation":0,"limits":{"memory_mib":128,"cpu_percent":6401,"disk_mib":256,"unlimited":{"disk":1}},"cpu":null,"jvm":{"mode":"x","profile":7,"extra_flags":[1]},"confirm_unlimited_cpu_contention":null}`,
	// SPEC-0005 subuser bodies (TASK-0047).
	`{"email":"friend@example.com","permissions":["server.console.read"]}`,
	`{"email":"a","permissions":["server.console.read","server.console.read",7,null]}`,
	`{"email":["x"],"permissions":"server.console.read","user_id":"usr_01m834d12we2e8b2v8d8353hcz"}`,
	`{"permissions":[]}`,
	// SPEC-0005 lifecycle bodies (TASK-0048).
	`{"action":"restart"}`, `{"action":"kill"}`,
	`{"name":"Lobby","description":"a\nb","external_id":"billing:42","owner_id":"usr_01m834d12we2e8b2v8d8353hcz"}`,
	`{"external_id":null}`, `{"description":"\u0007"}`, `{}`,
	`{"expected_generation":3,"egg_id":"egg_01m834d12we2e8b2v8d8353hcz","image_label":"Java 21","startup_label":"Default","variables":{"MOTD":"hi","EULA":"true"},"reinstall":true}`,
	`{"expected_generation":1,"image_label":"a","custom_image":"ghcr.io/x/y:1"}`,
	`{"expected_generation":1,"custom_image":"Not A Ref","variables":{"lower":"x","OK":7}}`,
	`{"variables":{"MOTD":"{{server.primary_port}}"},"image_label":"Alt"}`,
	`{"variables":[],"startup_label":"x"}`,
	`{"suspended":true}`, `{"suspended":"yes"}`, `{"installed":false}`, `{"installed":null,"x":1}`,
}

func checkBodies(t *testing.T, data []byte) {
	obj, err := jsonbody.Parse(data)
	if err != nil {
		if _, ok := errors.AsType[*problem.Error](err); !ok {
			t.Fatalf("non-problem error %v", err)
		}
		return
	}
	in, err := servershttp.ParseServerCreate(obj)
	if err == nil {
		if !ids.Valid(ids.Node, in.NodeID) || in.Limits.MemoryMiB < 128 || in.Limits.MemoryMiB > 1048576 ||
			in.Limits.CPUPercent < 10 || in.Limits.CPUPercent > 6400 || in.Limits.DiskMiB < 256 || in.Limits.DiskMiB > 1048576 ||
			(in.OwnerID != nil && !ids.Valid(ids.User, *in.OwnerID)) {
			t.Fatalf("invalid create input accepted: %+v", in)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("create decode: %v", err)
	}
	if up, err := servershttp.ParseResourcesUpdate(obj); err == nil {
		if up.ExpectedGeneration < 1 || (up.Limits == nil && up.CPU == nil && up.JVM == nil && up.IOWeight == nil && up.Container == nil) ||
			(up.Limits != nil && (up.Limits.CPUPercent < 10 || up.Limits.CPUPercent > 6400)) ||
			(up.CPU != nil && up.CPU.Mode != "shared" && up.CPU.Mode != "dedicated") ||
			(up.JVM != nil && len(up.JVM.ExtraFlags) > 32) {
			t.Fatalf("invalid resource update accepted: %+v", up)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("resource update decode: %v", err)
	}
	if in, err := servershttp.ParseSubuserCreate(obj); err == nil {
		if n := utf8.RuneCountInString(in.Email); n < 3 || n > 254 || len(in.Permissions) > 64 || len(obj) != 2 {
			t.Fatalf("invalid subuser create accepted: %+v", in)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("subuser create decode: %v", err)
	}
	if perms, err := servershttp.ParseSubuserUpdate(obj); err == nil {
		if len(perms) > 64 || len(obj) != 1 {
			t.Fatalf("invalid subuser update accepted: %v", perms)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("subuser update decode: %v", err)
	}
	if action, err := servershttp.ParsePower(obj); err == nil && action != "start" && action != "stop" && action != "restart" && action != "kill" {
		t.Fatalf("power action %q accepted", action)
	}
	checkLifecycleBodies(t, obj)
}

// checkLifecycleBodies: every accepted lifecycle body satisfies its limits
// (S-07; SPEC-0005 D24–D30).
func checkLifecycleBodies(t *testing.T, obj jsonbody.Object) {
	if in, err := servershttp.ParseServerDetails(obj); err == nil {
		if len(obj) == 0 || (in.Name != nil && !servers.ValidName(*in.Name)) || (in.Description != nil && !servers.ValidDescription(*in.Description)) ||
			(in.ExternalID != nil && !servers.ValidExternalID(*in.ExternalID)) || (in.OwnerID != nil && !ids.Valid(ids.User, *in.OwnerID)) {
			t.Fatalf("invalid details accepted: %+v", in)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("details decode: %v", err)
	}
	if name, desc, err := servershttp.ParseServerSettings(obj); err == nil {
		if (name != nil && !servers.ValidName(*name)) || (desc != nil && !servers.ValidDescription(*desc)) || len(obj) > 2 {
			t.Fatalf("invalid settings accepted: %v %v", name, desc)
		}
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("settings decode: %v", err)
	}
	if in, err := servershttp.ParseAdminStartup(obj); err == nil {
		if in.ExpectedGeneration < 1 || len(in.Variables) > 64 || (in.ImageLabel != nil && in.CustomImage != nil) ||
			(in.CustomImage != nil && !format.ValidImageRef(*in.CustomImage)) || (in.EggID != nil && !ids.Valid(ids.Egg, *in.EggID)) {
			t.Fatalf("invalid admin startup accepted: %+v", in)
		}
		checkVariables(t, in.Variables)
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("admin startup decode: %v", err)
	}
	if in, err := servershttp.ParseClientStartup(obj); err == nil {
		if len(in.Variables) > 64 || len(obj) > 2 {
			t.Fatalf("invalid client startup accepted: %+v", in)
		}
		checkVariables(t, in.Variables)
	} else if problem.CodeOf(err) != "validation_failed" {
		t.Fatalf("client startup decode: %v", err)
	}
	for _, name := range []string{"suspended", "installed"} {
		if _, err := servershttp.ParseFlag(obj, name); err == nil {
			if _, ok := obj[name].(bool); !ok || len(obj) != 1 {
				t.Fatalf("invalid %s body accepted: %v", name, obj)
			}
		} else if problem.CodeOf(err) != "validation_failed" {
			t.Fatalf("%s decode: %v", name, err)
		}
	}
}

func checkVariables(t *testing.T, vars map[string]secret.Secret) {
	for env, v := range vars {
		if len(v.Reveal()) > 4096 || env == "" || strings.ToUpper(env) != env || !format.ValidValueText(v.Reveal()) {
			t.Fatalf("invalid variable %q accepted", env)
		}
	}
}

// FuzzServerBodies fuzzes the create, resource, subuser, power and
// lifecycle body decoding (AC-44, JSON body decoding; SPEC-0005 subuser and
// lifecycle bodies).
// AC: SPEC-0005 AC-44
func FuzzServerBodies(f *testing.F) {
	for _, s := range createSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(checkBodies)
}

func TestAttackServerBodies(t *testing.T) {
	for _, s := range createSeeds {
		checkBodies(t, []byte(s))
	}
}
