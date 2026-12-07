package idmap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type fakeDocker []string

func (f fakeDocker) SecurityOptions(context.Context) ([]string, error) { return f, nil }

type failingDocker struct{}

func (failingDocker) SecurityOptions(context.Context) ([]string, error) {
	return nil, errors.New("down")
}

func files(t *testing.T, subuid, subgid string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	u, g := filepath.Join(dir, "subuid"), filepath.Join(dir, "subgid")
	if err := os.WriteFile(u, []byte(subuid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g, []byte(subgid), 0600); err != nil {
		t.Fatal(err)
	}
	return u, g
}

var seccomp = "name=seccomp,profile=builtin"

// AC-48 (idmap): native identity.
// AC: SPEC-0002 AC-48
func TestNativeIdentity(t *testing.T) {
	u, g := files(t, "", "")
	m, err := Detect(context.Background(), fakeDocker{seccomp, "name=cgroupns"}, u, g, "dockremap")
	if err != nil || m.Remapped {
		t.Fatalf("%+v, %v", m, err)
	}
	ids, err := m.HostIDs(IDs{UID: 988, GID: 988})
	if err != nil || ids != (IDs{UID: 988, GID: 988}) {
		t.Fatalf("%+v, %v", ids, err)
	}
	if _, err = m.HostIDs(IDs{UID: -1, GID: 1}); !errors.Is(err, ErrOutOfRange) {
		t.Fatal(err)
	}
}

// AC-48 (idmap): remapped base + id, out of range fails closed.
// AC: SPEC-0002 AC-48
func TestRemapped(t *testing.T) {
	u, g := files(t, "# comment\nother:100000:65536\ndockremap:231072:65536\n", "dockremap:300000:1000\n")
	m, err := Detect(context.Background(), fakeDocker{seccomp, "name=userns"}, u, g, "dockremap")
	if err != nil || m != (Mapping{Remapped: true, UIDBase: 231072, UIDSize: 65536, GIDBase: 300000, GIDSize: 1000}) {
		t.Fatalf("%+v, %v", m, err)
	}
	ids, err := m.HostIDs(IDs{UID: 988, GID: 988})
	if err != nil || ids != (IDs{UID: 232060, GID: 300988}) {
		t.Fatalf("%+v, %v", ids, err)
	}
	for _, c := range []IDs{{UID: 65536, GID: 0}, {UID: 0, GID: 1000}, {UID: 70000, GID: 2000}} {
		if _, err = m.HostIDs(c); !errors.Is(err, ErrOutOfRange) {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}

// AC-48 (idmap): several ranges, a missing entry, malformed entries and a
// failing Docker fail closed.
// AC: SPEC-0002 AC-48
func TestFailClosed(t *testing.T) {
	good := "dockremap:231072:65536\n"
	for name, c := range map[string][2]string{
		"several uid ranges": {good + "dockremap:400000:65536\n", good},
		"several gid ranges": {good, good + "dockremap:400000:65536\n"},
		"missing uid entry":  {"other:1:2\n", good},
		"missing gid entry":  {good, ""},
		"malformed base":     {"dockremap:x:65536\n", good},
		"zero size":          {"dockremap:231072:0\n", good},
		"zero base":          {"dockremap:0:65536\n", good},
		"overflow":           {"dockremap:4294967000:65536\n", good},
	} {
		u, g := files(t, c[0], c[1])
		if _, err := Detect(context.Background(), fakeDocker{"name=userns"}, u, g, "dockremap"); !errors.Is(err, ErrMapping) {
			t.Errorf("%s: %v", name, err)
		}
	}
	u, g := files(t, good, good)
	if _, err := Detect(context.Background(), fakeDocker{"name=userns"}, u, filepath.Join(t.TempDir(), "missing"), "dockremap"); !errors.Is(err, ErrMapping) {
		t.Fatal(err)
	}
	if _, err := Detect(context.Background(), fakeDocker{"name=userns"}, u, g, "dock:remap"); !errors.Is(err, ErrMapping) {
		t.Fatal(err)
	}
	if _, err := Detect(context.Background(), failingDocker{}, u, g, "dockremap"); err == nil {
		t.Fatal("docker failure accepted")
	}
	if !remapped("name=userns,foo=bar") || remapped("name=usernsx") {
		t.Fatal("security option matching")
	}
}
