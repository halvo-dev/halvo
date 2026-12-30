package platform

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/hostnet"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
)

// parentFilter is the nftables table on the --macvlan-parent interface.
const parentFilter = macvlan.ParentFamily + " " + macvlan.ParentTable

// daemonTables are the nftables tables of the daemon's network guards in the
// network namespace of the node. A server in the host network has one more
// (hostnet.TableServer).
var daemonTables = []string{network.TableFamily + " " + network.TableName, parentFilter, hostnet.NodeTable}

// leftoverTables lists the daemon's tables that exist, as "<family> <name>". A
// table with a similar name belongs to somebody else.
func leftoverTables(ctx context.Context, o UninstallOptions) []string {
	list, err := o.System.Run(ctx, "nft", "list", "tables")
	if err != nil {
		return nil // no nft
	}
	var out []string
	for line := range strings.Lines(string(list)) {
		table, ok := strings.CutPrefix(strings.TrimSpace(line), "table ")
		if !ok {
			continue
		}
		if _, host := hostnet.TableServer(table); host || slices.Contains(daemonTables, table) {
			out = append(out, table)
		}
	}
	return out
}

// parentSlices are the slices above those of the servers, the innermost first.
var parentSlices = []string{hostnet.ParentPath, filepath.Dir(hostnet.ParentPath)}

// serverSlices lists the slices of the servers in the host network that exist.
func serverSlices(o UninstallOptions) []string {
	entries, _ := os.ReadDir(filepath.Join(o.CgroupRoot, hostnet.ParentPath))
	var out []string
	for _, e := range entries {
		if _, ok := hostnet.SliceServer(e.Name()); ok && e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// unusedParent reports that the slice at path exists and has nothing in it, not
// even a cgroup of somebody else.
func unusedParent(o UninstallOptions, path string) bool {
	dir := filepath.Join(o.CgroupRoot, path)
	entries, err := os.ReadDir(dir)
	return err == nil && !slices.ContainsFunc(entries, fs.DirEntry.IsDir) && sliceEmpty(dir) == nil
}

// leftoverSlices lists the daemon's slices that exist, but not a parent that
// somebody else uses.
func leftoverSlices(o UninstallOptions) []string {
	out := serverSlices(o)
	for _, path := range parentSlices {
		if unusedParent(o, path) {
			out = append(out, filepath.Base(path))
		}
	}
	return out
}

// removeSlices stops the daemon's slices once the containers are gone. systemd
// ends every process in a slice that it stops, so a slice that holds one stays,
// and so does the table that belongs to it: held has its server.
func removeSlices(ctx context.Context, o UninstallOptions, code *int) (held map[string]bool) {
	held = map[string]bool{}
	stop := func(slice string) {
		uninstallStep(ctx, o, code, "remove the slice "+slice, "systemctl", "stop", "--", slice)
	}
	for _, slice := range serverSlices(o) {
		if err := sliceEmpty(filepath.Join(o.CgroupRoot, hostnet.ParentPath, slice)); err != nil {
			id, _ := hostnet.SliceServer(slice)
			*code, held[id] = 1, true
			sayf(o.Out, "the slice %s and its rules stay: %v\n", slice, err)
			continue
		}
		stop(slice)
	}
	for _, path := range parentSlices {
		if unusedParent(o, path) {
			stop(filepath.Base(path))
		}
	}
	return held
}

// sliceEmpty returns an error unless the cgroup at dir is gone or holds no
// process, also not further down.
func sliceEmpty(dir string) error {
	events, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) //nolint:gosec // a path of the daemon
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !strings.Contains("\n"+string(events), "\npopulated 0\n"):
		return errors.New("a process still runs in it")
	}
	return nil
}

// removeTables deletes the daemon's tables but those that guard the servers in
// held.
func removeTables(ctx context.Context, o UninstallOptions, code *int, tables []string, held map[string]bool) {
	for _, table := range tables {
		if id, _ := hostnet.TableServer(table); held[id] || table == hostnet.NodeTable && len(held) > 0 {
			continue
		}
		uninstallStep(ctx, o, code, "delete the nftables table "+table, "nft", append([]string{"delete", "table"}, strings.Fields(table)...)...)
	}
}

// releaseParent deletes the filter on the macvlan parent interface on an
// uninstall that keeps the containers. Every other rule of the daemon matches
// only traffic of its containers. This one also sees the node's own traffic: it
// lets the addresses pass that the node had while the daemon ran, so after a
// change of the address it would drop packets of the node itself. While a
// macvlan server runs, the filter stays, because it keeps that server from the
// node (S-15).
func releaseParent(ctx context.Context, o UninstallOptions, code *int) {
	if _, err := os.Lstat(filepath.Join(o.Config.StateDir, macvlan.StateFile)); err != nil {
		return // the node never had the mode
	}
	if !slices.Contains(leftoverTables(ctx, o), parentFilter) {
		return
	}
	running, err := o.System.Run(ctx, "docker", dockerArgs(o.Config, "ps", "--quiet", "--filter", "label="+macvlan.SandboxLabel, "--filter", "network="+macvlan.NetworkName)...)
	if err == nil && strings.TrimSpace(string(running)) == "" {
		removeTables(ctx, o, code, []string{parentFilter}, nil)
		return
	}
	why := "macvlan servers still run, and it keeps them from this node"
	if err != nil {
		why = fmt.Sprintf("Docker did not say whether macvlan servers still run: %v", err)
	}
	sayf(o.Out, "kept: the nftables table %s (%s). It is gone after a reboot. If the address of this node changes before that, delete it: nft delete table %s\n", parentFilter, why, parentFilter)
}
