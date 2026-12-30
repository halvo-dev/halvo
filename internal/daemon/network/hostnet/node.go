package hostnet

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// nodeGuard is the verified table of the node (NodeRuleset).
type nodeGuard struct {
	cgroup Cgroup // of the parent slice
	// live are the servers whose sockets may send and receive, with their slices.
	live map[string]Cgroup
	// wireguard is what the table had learned when it was last read.
	wireguard []tunnelPort
	// unsure: the last change for live failed. The kernel has the rules for the old
	// or for the new servers.
	unsure bool
	// fixed is the hash of the listing without the rules for live and without
	// wireguard. It is empty as long as this daemon could not write the table.
	fixed string
}

// tunnelPort is a port in wireguardSet and the seconds until it is forgotten.
type tunnelPort struct {
	port    uint16
	expires int
}

// usable reports whether the node can have the mode at all. Its table is there
// from the start of the daemon on, before a server needs it: it also cuts off a
// container that somebody starts without the daemon.
func (m *Manager) usable() bool { return m.Allowed && m.CgroupDriver == "systemd" }

// splitNode separates the rules for the live servers and the ports of WireGuard
// from the rest of a listing.
func splitNode(canonical string) (fixed string, live []string, wireguard []tunnelPort) {
	var rest []string
	for line := range strings.SplitSeq(canonical, "\n") {
		if slice, ok := liveRule(line); ok {
			live = append(live, slice)
			continue
		}
		if set, ports, ok := wireguardLine(line); ok {
			line, wireguard = set, ports
		}
		rest = append(rest, line)
	}
	slices.Sort(live)
	return strings.Join(rest, "\n"), live, wireguard
}

// wireguardLine takes the elements out of the line for wireguardSet.
func wireguardLine(line string) (string, []tunnelPort, bool) {
	text, ok := strings.CutPrefix(line, "set ")
	var set map[string]json.RawMessage
	if !ok || json.Unmarshal([]byte(text), &set) != nil || string(set["name"]) != strconv.Quote(wireguardSet) {
		return "", nil, false
	}
	var elements []struct {
		Elem struct {
			Val     uint16 `json:"val"`
			Expires int    `json:"expires"`
		} `json:"elem"`
	}
	var ports []tunnelPort
	if json.Unmarshal(set["elem"], &elements) == nil {
		for _, e := range elements {
			if e.Elem.Val != 0 && e.Elem.Expires > 0 && len(ports) < wireguardPorts {
				ports = append(ports, tunnelPort{e.Elem.Val, min(e.Elem.Expires, int(wireguardMemory/time.Second))})
			}
		}
	}
	delete(set, "elem")
	rest, err := json.Marshal(set) // map keys are sorted
	return "set " + string(rest), ports, err == nil
}

// liveRule returns the slice that a rule of the chain servers accepts, and
// nothing for every other line.
func liveRule(line string) (string, bool) {
	text, ok := strings.CutPrefix(line, "rule ")
	var rule struct {
		Chain string `json:"chain"`
		Expr  []struct {
			Match *struct {
				Op    string          `json:"op"`
				Left  json.RawMessage `json:"left"`
				Right json.RawMessage `json:"right"`
			} `json:"match"`
			Accept json.RawMessage `json:"accept"`
		} `json:"expr"`
	}
	if !ok || json.Unmarshal([]byte(text), &rule) != nil || rule.Chain != "servers" || len(rule.Expr) != 2 || rule.Expr[0].Match == nil || rule.Expr[1].Accept == nil {
		return "", false
	}
	// A slice that is gone is a number.
	slice := string(rule.Expr[0].Match.Right)
	if s, err := strconv.Unquote(slice); err == nil {
		slice = s
	}
	return slice, rule.Expr[0].Match.Op == "==" && strings.Contains(string(rule.Expr[0].Match.Left), `"cgroupv2"`)
}

func paths(live map[string]Cgroup) []string {
	var out []string
	for id := range live {
		out = append(out, slicePath(id))
	}
	slices.Sort(out)
	return out
}

// writeNodeLocked writes the table of the node for live and reads it back. A
// server whose slice is no longer the one that its guard was made for is left
// out. After an error the next check writes it again.
func (m *Manager) writeNodeLocked(ctx context.Context, live map[string]Cgroup) error {
	all := live
	live = map[string]Cgroup{}
	for id, want := range all {
		if got, _, err := m.Host.Cgroup(slicePath(id)); err == nil && got == want {
			live[id] = want
		}
	}
	var wireguard []tunnelPort
	if m.node != nil {
		m.node.live, m.node.unsure = live, true
		wireguard = m.node.wireguard
	}
	parent, _, err := m.Host.Cgroup(ParentPath)
	if err != nil {
		if err = m.startSlice(ctx, ParentSlice); err != nil {
			return failed("creating the slice of the node", err)
		}
		if parent, _, err = m.Host.Cgroup(ParentPath); err != nil {
			return failed("the slice of the node is missing", err)
		}
	}
	script, err := NodeRuleset(slices.Collect(maps.Keys(live)), wireguard...)
	if err != nil {
		return failed("generating the rules of the node", err)
	}
	if err = m.apply(ctx, script); err != nil {
		return failed("applying the rules of the node", err)
	}
	listing, err := m.list(ctx, nodeTable)
	if err != nil {
		return failed("reading the rules of the node", err)
	}
	fixed, inKernel, wireguard := splitNode(listing)
	if err = verifyListing(listing, script, ParentPath); err != nil || !slices.Equal(inKernel, paths(live)) {
		return failed("verifying the rules of the node", err)
	}
	// The rules hold the IDs of the cgroups. They must be those that are there.
	if id, _, err := m.Host.Cgroup(ParentPath); err != nil || id != parent {
		return failed("the slice of the node was replaced", err)
	}
	for id, want := range live {
		if got, _, err := m.Host.Cgroup(slicePath(id)); err != nil || got != want {
			return failed("the slice was replaced", err)
		}
	}
	m.node = &nodeGuard{cgroup: parent, live: live, wireguard: wireguard, fixed: hash(fixed)}
	return nil
}

// listNodeLocked returns the slices that the table of the node lets through, and
// an error when anything else in it is not as it was written.
func (m *Manager) listNodeLocked(ctx context.Context) ([]string, error) {
	n := m.node
	if n == nil {
		return nil, failed("the table of the node is missing", nil)
	}
	if id, _, err := m.Host.Cgroup(ParentPath); err != nil || id != n.cgroup {
		return nil, failed("the slice of the node was replaced", err)
	}
	listing, err := m.list(ctx, nodeTable)
	if err != nil {
		return nil, failed("reading the rules of the node", err)
	}
	fixed, live, wireguard := splitNode(listing)
	n.wireguard = wireguard
	if hash(fixed) != n.fixed {
		return nil, failed("the table of the node deviates from the generated rules", nil)
	}
	return live, nil
}

// checkNodeLocked verifies the table of the node.
func (m *Manager) checkNodeLocked(ctx context.Context) error {
	inKernel, err := m.listNodeLocked(ctx)
	if err != nil {
		return err
	}
	if m.node.unsure {
		return m.writeNodeLocked(ctx, m.node.live)
	}
	// Only the rule for a slice that somebody has removed may differ: it matches
	// nothing any more. The guard of that server fails by itself.
	gone := 0
	for id, want := range m.node.live {
		if i := slices.Index(inKernel, slicePath(id)); i >= 0 {
			inKernel = slices.Delete(inKernel, i, i+1)
		} else if got, _, err := m.Host.Cgroup(slicePath(id)); err == nil && got == want {
			return failed("the table of the node lacks a server", nil)
		} else {
			gone++
		}
	}
	if len(inKernel) != gone || slices.ContainsFunc(inKernel, func(s string) bool { return strings.Contains(s, "/") }) {
		return failed("the table of the node lets something else through", nil)
	}
	if gone > 0 {
		return m.writeNodeLocked(ctx, m.node.live)
	}
	return nil
}

// ensureNodeLocked verifies the table of the node, or writes it when that never
// worked so far. No server runs then.
func (m *Manager) ensureNodeLocked(ctx context.Context) error {
	if !m.usable() || m.node != nil && m.node.fixed != "" {
		return m.checkNodeLocked(ctx)
	}
	if err := m.writeNodeLocked(ctx, nil); err != nil {
		return err
	}
	m.persistLocked()
	return nil
}

// cutOffLocked drops every packet of the servers from now on, in both directions
// and on connections that exist, by taking them out of the table of the node.
func (m *Manager) cutOffLocked(ctx context.Context, serverIDs ...string) error {
	if m.node == nil && !m.usable() {
		return failed("the table of the node is missing", nil)
	}
	live := map[string]Cgroup{}
	if m.node != nil {
		live = maps.Clone(m.node.live)
	}
	for _, id := range serverIDs {
		delete(live, id)
	}
	return m.writeNodeLocked(ctx, live)
}

// adoptNodeLocked takes over the table that the last daemon has written, for the
// servers in m.previous that still run. Without it none of them is trusted: they
// are cut off, and Reattach refuses them.
func (m *Manager) adoptNodeLocked(ctx context.Context, last *record) {
	running := map[string]Cgroup{}
	for id, r := range m.previous {
		if got, populated, err := m.Host.Cgroup(slicePath(id)); err == nil && populated && got == r.Cgroup && r.Guard != "" {
			running[id] = r.Cgroup
		}
	}
	if last != nil && len(running) > 0 {
		m.node = &nodeGuard{cgroup: last.Cgroup, live: running, fixed: last.Guard}
		_, err := m.listNodeLocked(ctx)
		if err == nil {
			// An interrupted change may have left other servers in it.
			err = m.writeNodeLocked(ctx, running)
		}
		if err == nil {
			return
		}
		m.logger().Error("the table for all servers in host mode is not the one of the last daemon; these servers are stopped", "error", err.Error())
	}
	for id, r := range m.previous {
		m.previous[id] = record{Cgroup: r.Cgroup}
	}
	if last == nil && !m.usable() {
		return
	}
	m.node = &nodeGuard{unsure: true}
	if listing, err := m.list(ctx, nodeTable); err == nil && last != nil {
		_, _, m.node.wireguard = splitNode(listing)
	}
	if err := m.writeNodeLocked(ctx, nil); err != nil {
		m.logger().Error("the table for all servers in host mode is not loaded; the mode is not available until it is", "error", err.Error())
	}
}

// dropNodeLocked removes the table of the node once the operator has withdrawn
// the mode and nothing can send past it any more: no slice is left, and no socket
// of one that another process holds.
func (m *Manager) dropNodeLocked(ctx context.Context) {
	if m.Allowed || m.node == nil || len(m.guards)+len(m.previous) != 0 {
		return
	}
	if idle, err := m.Host.Idle(ParentPath); !idle && !errors.Is(err, os.ErrNotExist) {
		return
	}
	if err := m.apply(ctx, RemoveRuleset(nodeTable)); err != nil {
		m.logger().Warn("removing the table for all servers in host mode failed", "error", err.Error())
		return
	}
	m.node = nil
	if err := m.stopSlice(ctx, ParentSlice); err != nil {
		m.logger().Warn("removing the slice for all servers in host mode failed", "error", err.Error())
	}
	m.persistLocked()
}
