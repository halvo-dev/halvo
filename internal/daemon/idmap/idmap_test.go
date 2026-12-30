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

// A rootless Docker: its user is the container's root, and the subordinate
// range begins with the ID 1. Any other mapping fails closed, above all one
// with the root of the machine in it.
//
// Task: TASK-0585 AC-01
func TestAttackRootlessMapping(t *testing.T) {
	const uids, gids = "         0        995          1\n         1     300000      65536\n", "0 994 1\n1 400000 1000\n"
	m, err := Rootless(uids, gids)
	if err != nil || m != (Mapping{Remapped: true, Rootless: true, RootUID: 995, RootGID: 994, UIDBase: 300000, UIDSize: 65536, GIDBase: 400000, GIDSize: 1000}) {
		t.Fatalf("%+v, %v", m, err)
	}
	for container, want := range map[IDs]IDs{{}: {UID: 995, GID: 994}, {UID: 1, GID: 1}: {UID: 300000, GID: 400000}, {UID: 988, GID: 988}: {UID: 300987, GID: 400987}, {UID: 65536, GID: 1000}: {UID: 365535, GID: 400999}} {
		if got, err := m.HostIDs(container); err != nil || got != want {
			t.Errorf("%v: %v, %v; want %v", container, got, err, want)
		}
	}
	for _, container := range []IDs{{UID: 65537, GID: 1}, {UID: 1, GID: 1001}, {UID: -1, GID: 1}, {UID: 1, GID: -1}} {
		if got, err := m.HostIDs(container); !errors.Is(err, ErrOutOfRange) {
			t.Errorf("%v: %v, %v", container, got, err)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "the machine's own": "0 0 4294967295\n", "root of the machine": "0 0 1\n1 300000 65536\n",
		"range with root": "0 995 1\n1 0 65536\n", "more than the user": "0 995 2\n2 300000 65536\n", "user in its range": "0 995 1\n1 900 65536\n",
		"no range": "0 995 1\n", "two ranges": "0 995 1\n1 300000 10\n11 400000 10\n", "gap": "0 995 1\n2 300000 65536\n",
		"empty range": "0 995 1\n1 300000 0\n", "beyond the IDs": "0 995 1\n1 4294967290 65536\n", "text": "0 995 1\n1 x 65536\n",
	} {
		if m, err := Rootless(bad, gids); !errors.Is(err, ErrMapping) {
			t.Errorf("uid_map %s: %+v, %v", name, m, err)
		}
		if m, err := Rootless(uids, bad); !errors.Is(err, ErrMapping) {
			t.Errorf("gid_map %s: %+v, %v", name, m, err)
		}
	}
}

// No ID of the containers is a user, a group or in a range of somebody else:
// that includes the first and the last one. The entry of Docker's own user is
// the range itself, by its name or its number.
//
// Task: TASK-0585 AC-01
func TestAttackRootlessExclusive(t *testing.T) {
	m, err := Rootless("0 995 1\n1 300000 65536\n", "0 994 1\n1 400000 1000\n")
	if err != nil {
		t.Fatal(err)
	}
	const users, own = "root:x:0:0:root:/root:/bin/bash\ndocker-user:x:995:994::/x:/bin/false\n", "docker-user:300000:65536\n995:300000:65536\n"
	const ownGroups = "docker-user:400000:1000\n"
	for name, tc := range map[string]struct {
		a      Accounts
		shared bool
	}{
		"nobody else":         {a: Accounts{Users: users, Groups: "root:x:0:\n", SubUID: own, SubGID: ownGroups}},
		"next to it":          {a: Accounts{Users: users + "a:x:299999:399999::/:\nb:x:365536:401000::/:\n", Groups: "a:x:399999:\nb:x:401000:\n", SubUID: own + "a:234464:65536\nb:365536:65536\n", SubGID: ownGroups + "a:334464:65536\nb:401000:65536\n"}},
		"broken lines":        {a: Accounts{Users: "x\n+::::::\na:x:y:z::\n", Groups: "\n#b:x:400000\n", SubUID: "#a:300000:1\na:x:1\na:300000\n", SubGID: "a:400000:0\na:400500:0\na:-1:9999999\n"}},
		"first user":          {a: Accounts{Users: "a:x:300000:1::/:\n"}, shared: true},
		"last user":           {a: Accounts{Users: "a:x:365535:1::/:\n"}, shared: true},
		"group of a user":     {a: Accounts{Users: "a:x:1:400000::/:\n"}, shared: true},
		"first group":         {a: Accounts{Groups: "a:x:400000:\n"}, shared: true},
		"last group":          {a: Accounts{Groups: "a:x:400999:b,c\n"}, shared: true},
		"range from below":    {a: Accounts{SubUID: own + "a:234465:65536\n"}, shared: true},
		"range from above":    {a: Accounts{SubUID: own + "a:365535:65536\n"}, shared: true},
		"range around it":     {a: Accounts{SubUID: "a:100000:1000000\n"}, shared: true},
		"range in it":         {a: Accounts{SubGID: "a:400500:1\n"}, shared: true},
		"range of a number":   {a: Accounts{Users: users, SubUID: "996:300000:65536\n"}, shared: true},
		"range of all groups": {a: Accounts{SubGID: "a:0:4294967295\n"}, shared: true},
	} {
		if err := m.Exclusive(tc.a); errors.Is(err, ErrShared) != tc.shared || (err != nil) != tc.shared {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The ordinary users of a machine.
	if m, err = Rootless("0 995 1\n1 1000 65536\n", "0 994 1\n1 1000 65536\n"); err != nil {
		t.Fatal(err)
	}
	if err := m.Exclusive(Accounts{Users: users + "jo:x:1000:1000::/home/jo:/bin/bash\n"}); !errors.Is(err, ErrShared) {
		t.Errorf("the first ordinary user: %v", err)
	}
}
