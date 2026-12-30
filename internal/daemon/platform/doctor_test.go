package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/doctor"
	"github.com/halvo/halvo/internal/daemon/platform/config"
	"github.com/halvo/halvo/internal/daemon/runtime/docker"
)

type fakeDoctorRuntime struct {
	closed   bool
	version  string // "" is a supported 29.8.2
	store    docker.ImageStore
	storeErr error
	// unsealed and unsealedErr are the answer about the running containers.
	unsealed    int
	unsealedErr error
	rootless    bool
}

func (f *fakeDoctorRuntime) ImageStore(context.Context) (docker.ImageStore, error) {
	return f.store, f.storeErr
}

func (f *fakeDoctorRuntime) SecurityOptions(context.Context) ([]string, error) {
	options := []string{"name=seccomp,profile=builtin", "name=cgroupns"}
	if f.rootless {
		options = append(options, "name=rootless")
	}
	return options, nil
}
func (f *fakeDoctorRuntime) Root() string { return "/var/lib/docker" }
func (f *fakeDoctorRuntime) Version() string {
	if f.version == "" {
		return "29.8.2"
	}
	return f.version
}
func (f *fakeDoctorRuntime) Close() error                                      { f.closed = true; return nil }
func (f *fakeDoctorRuntime) Component(context.Context, string) (string, error) { return "", nil }
func (f *fakeDoctorRuntime) Unsealed(context.Context) (int, error) {
	return f.unsealed, f.unsealedErr
}
func (f *fakeDoctorRuntime) ComponentVersions(context.Context) (string, string, string, error) {
	return f.Version(), "v2.1.4", "1.2.5", nil
}

func doctorChecks(t *testing.T, args ...string) map[string]doctor.Check {
	t.Helper()
	c, err := config.Parse(append([]string{"doctor", "--json", "--state-dir", t.TempDir()}, args...))
	if err != nil {
		t.Fatal(err)
	}
	return runDoctor(t, c)
}

// runDoctor returns the checks of a doctor with --json.
func runDoctor(t *testing.T, c config.Config) map[string]doctor.Check {
	t.Helper()
	var out bytes.Buffer
	Doctor(t.Context(), c, &out)
	var parsed struct {
		Checks []doctor.Check `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	m := map[string]doctor.Check{}
	for _, ch := range parsed.Checks {
		m[ch.ID] = ch
	}
	return m
}

// The doctors' Docker client is built from a valid image policy; the old
// policy (prefix "docker.io/") was refused, so `halvod doctor` always
// reported Docker unreachable.
func TestDoctorPolicyIsValid(t *testing.T) {
	if _, err := doctorPolicy(); err != nil {
		t.Fatalf("doctor policy: %v", err)
	}
}

// A reachable Docker is reported reachable by the full doctor and by
// doctor --quick; an unreachable one fails both.
func TestDoctorReportsDockerReachable(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	fake := &fakeDoctorRuntime{}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return fake, nil }
	if ch := doctorChecks(t)["docker_data_root"]; ch.Status == doctor.Failed || ch.Detail == "Docker unreachable" {
		t.Fatalf("full doctor: %+v", ch)
	}
	if !fake.closed {
		t.Fatal("the runtime was not closed")
	}
	if ch := doctorChecks(t, "--quick")["docker"]; ch.Status != doctor.OK {
		t.Fatalf("quick doctor: %+v", ch)
	}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return nil, errors.New("no socket") }
	if ch := doctorChecks(t)["docker_data_root"]; ch.Status != doctor.Failed || ch.Detail != "Docker unreachable" {
		t.Fatalf("full doctor without Docker: %+v", ch)
	}
	if ch := doctorChecks(t, "--quick")["docker"]; ch.Status != doctor.Failed {
		t.Fatalf("quick doctor without Docker: %+v", ch)
	}
}

func TestDoctorRequiresUsernsForHalvoConfiguredDocker(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	c, err := config.Parse([]string{"doctor", "--json", "--state-dir", t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	Doctor(t.Context(), c, &out)
	if strings.Contains(out.String(), `"docker_userns_remap"`) {
		t.Fatalf("unexpected managed Docker check: %s", &out)
	}
	if err := os.WriteFile(filepath.Join(c.StateDir, ".docker-configured-by-halvo"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if rc := Doctor(t.Context(), c, &out); rc != 2 {
		t.Errorf("exit %d, want 2: %s", rc, &out)
	}
	var parsed struct {
		Checks []doctor.Check `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatal(err)
	}
	for _, ch := range parsed.Checks {
		if ch.ID == "docker_userns_remap" && ch.Status == doctor.Failed && strings.Contains(ch.Fix, "userns-remap") && strings.Contains(ch.Fix, "restart Docker") {
			return
		}
	}
	t.Fatalf("missing userns-remap failure and fix: %s", &out)
}

// T-C02 (D47): Docker before 29.4.3 lacks the default seccomp and AppArmor
// rules against CVE-2026-31431 ("Copy Fail"). RequireDocker, which
// `halvod run` calls before anything else touches Docker, and
// `halvod doctor --quick` refuse it with the minimum and the CVE.
func TestDockerMinimumCopyFail(t *testing.T) {
	for version, ok := range map[string]bool{
		"29.4.3": true, "29.4.4": true, "29.5.0": true, "29.10.0": true, "30.0.0": true, "29.4.3+dfsg1": true,
		"29.4.2": false, "29.3.9": false, "29.0.0": false, "28.5.2": false, "29.4.3-rc.1": false,
		"29": false, "29.4": false, "": false, "v29.10.0": false,
	} {
		err := RequireDocker(version)
		if (err == nil) != ok {
			t.Fatalf("RequireDocker(%q) = %v, want ok=%v", version, err, ok)
		}
		if err != nil && !strings.Contains(err.Error(), "29.4.3 or newer") {
			t.Fatalf("RequireDocker(%q) message %q lacks the minimum", version, err)
		}
	}
	if err := RequireDocker("29.4.2"); err == nil || !strings.Contains(err.Error(), "CVE-2026-31431") {
		t.Fatalf("too-old message %v lacks the CVE", err)
	}
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	fake := &fakeDoctorRuntime{version: "29.4.2"}
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return fake, nil }
	ch := doctorChecks(t, "--quick")["docker"]
	if ch.Status != doctor.Failed || !strings.Contains(ch.Detail, "Docker 29.4.2 is too old") || !strings.Contains(ch.Fix, "29.4.3") {
		t.Fatalf("quick doctor on Docker 29.4.2: %+v", ch)
	}
}

// SPEC-0017 D12: the doctor reports on HTTP-01 only on a node that uses it.
// Task: TASK-0583 AC-03
func TestDoctorShowsHTTP01(t *testing.T) {
	saved := openDoctorRuntime
	t.Cleanup(func() { openDoctorRuntime = saved })
	openDoctorRuntime = func(context.Context, config.Config) (doctorRuntime, error) { return &fakeDoctorRuntime{}, nil }
	if ch := doctorChecks(t, "--tls-acme-domain", "node1.example.com")["acme_http01"]; !strings.Contains(ch.Detail, "HTTP-01 for node1.example.com on :80") {
		t.Fatalf("HTTP-01 node: %+v", ch)
	}
	for _, args := range [][]string{{"--listen", ":443", "--tls-acme-domain", "node1.example.com"}, nil} {
		if ch, ok := doctorChecks(t, args...)["acme_http01"]; ok {
			t.Fatalf("%v: %+v", args, ch)
		}
	}
}
