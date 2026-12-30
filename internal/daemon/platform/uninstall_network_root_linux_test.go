//go:build linux && halvo_root

package platform

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/daemon/network/nfttest"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// netRootSystem runs nft and the stop of a slice for real and only records
// everything else.
type netRootSystem struct{ recordSystem }

func (s *netRootSystem) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "nft" || name == "systemctl" && strings.HasSuffix(args[len(args)-1], ".slice") {
		return exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // fixed tools on names of the test
	}
	return s.recordSystem.Run(ctx, name, args...)
}

// SPEC-0017 D6 with the nftables and the systemd of a node: --purge removes the
// tables and slices of the network modes and nothing else; a slice that a process
// still runs in stays with the rules that guard it. Without --purge the rules
// for the servers stay, and the filter on the macvlan parent goes.
//
// Task: TASK-0559 AC-05
func TestRootUninstallNetworkModes(t *testing.T) {
	nfttest.LockHostTable(t)
	const unit = "halvo-it-held.service"
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput() //nolint:gosec // fixed tools on names of the test
		if err != nil {
			t.Fatalf("%s %q: %v: %s", name, args, err, out)
		}
		return string(out)
	}
	foreign := []string{"inet halvo_hostile", "inet halvo_host_other", "ip halvo_host", "netdev halvo"}
	const foreignSlice = "halvo-hostile.slice"
	cleanup := func() {
		for _, args := range [][]string{{"systemctl", "stop", unit}, {"systemctl", "stop", runtime.HostSlice(hostServer), runtime.HostSlice(otherServer), hostnet.ParentSlice, foreignSlice}} {
			_ = exec.CommandContext(context.Background(), args[0], args[1:]...).Run() //nolint:gosec // names of the test
		}
		for _, table := range append([]string{"inet halvo", parentFilter, hostnet.NodeTable, hostServerTable, "inet halvo_host_" + otherServer}, foreign...) {
			_ = exec.CommandContext(context.Background(), "nft", append([]string{"delete", "table"}, strings.Fields(table)...)...).Run() //nolint:gosec // names of the test
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	for _, slice := range []string{hostnet.ParentSlice, runtime.HostSlice(hostServer), foreignSlice} {
		run("systemctl", "start", "--", slice)
	}
	run("systemd-run", "--unit", unit, "--slice", runtime.HostSlice(otherServer), "sleep", "600")
	apply := func(script string, err error) {
		t.Helper()
		if err == nil {
			err = macvlan.ExecNFT{}.Apply(t.Context(), script)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(hostnet.NodeRuleset([]string{hostServer, otherServer}))
	for _, id := range []string{hostServer, otherServer} {
		apply(hostnet.Ruleset(hostnet.Rules{ServerID: id}))
	}
	for _, table := range append([]string{"inet halvo", parentFilter}, foreign...) {
		run("nft", append([]string{"add", "table"}, strings.Fields(table)...)...)
	}
	tables := func(want ...string) {
		t.Helper()
		var got []string
		for line := range strings.Lines(run("nft", "list", "tables")) {
			table := strings.TrimPrefix(strings.TrimSpace(line), "table ")
			if strings.Contains(table, "halvo") {
				got = append(got, table)
			}
		}
		want = append(want, foreign...)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("tables %q, want %q", got, want)
		}
	}
	there := func(slice string) bool {
		path := hostnet.ParentPath + "/" + slice
		if slice == hostnet.ParentSlice || slice == foreignSlice {
			path = "halvo.slice/" + slice
		}
		_, err := os.Stat(filepath.Join("/sys/fs/cgroup", path))
		return err == nil
	}
	uninstall := func(purge bool) (int, string) {
		t.Helper()
		c, base := purgeHost(t)
		c.Purge = purge
		if err := os.WriteFile(filepath.Join(c.StateDir, macvlan.StateFile), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := Uninstall(t.Context(), UninstallOptions{Config: c, In: strings.NewReader("purge\n"), Out: &out, System: &netRootSystem{}, PanelInstalled: noPanel, DpkgLock: freeLock,
			Containers: &fakeContainers{log: new([]string)}, Mountinfo: noMounts,
			EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls"), InstallLog: filepath.Join(base, "install.log")})
		return code, out.String()
	}

	if code, out := uninstall(false); code != 0 || !there(runtime.HostSlice(hostServer)) {
		t.Fatalf("exit %d: %s", code, out)
	}
	tables("inet halvo", hostnet.NodeTable, hostServerTable, "inet halvo_host_"+otherServer)

	code, out := uninstall(true)
	if code != 1 || !strings.Contains(out, "the slice "+runtime.HostSlice(otherServer)+" and its rules stay: a process still runs in it") {
		t.Fatalf("exit %d: %s", code, out)
	}
	tables(hostnet.NodeTable, "inet halvo_host_"+otherServer)
	if there(runtime.HostSlice(hostServer)) || strings.TrimSpace(run("systemctl", "is-active", unit)) != "active" {
		t.Fatal("the empty slice stayed, or the process in the other one was ended")
	}

	run("systemctl", "stop", unit)
	if code, out = uninstall(true); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	tables()
	for slice, want := range map[string]bool{runtime.HostSlice(otherServer): false, hostnet.ParentSlice: false, foreignSlice: true} {
		if there(slice) != want {
			t.Errorf("the slice %s is there: %t", slice, !want)
		}
	}
}
