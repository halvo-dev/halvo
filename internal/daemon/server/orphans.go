package server

import (
	"context"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// MaxOrphans bounds NodeRuntimeReport.orphans (node_link.proto).
const MaxOrphans = 100

// Orphans lists the containers with the Halvo labels whose server this
// daemon does not know (SPEC-0014 D2): no spec and no open command. They are
// only reported (node page, halvod doctor); the daemon never marks them
// offline, stops or deletes them. Containers without the labels are not
// listed at all. At most MaxOrphans, ordered by container ID, each field cut
// to its contract bound. A runtime without an inventory reports none.
func (m *Manager) Orphans(ctx context.Context) ([]*daemonv1.OrphanContainer, error) {
	inv, ok := m.options.Runtime.(runtime.Inventory)
	if !ok {
		return nil, nil
	}
	// The known set is taken before the listing (review L1): a server
	// whose deletion ends between the two steps is still known, so its
	// last container is never reported as an orphan.
	m.runtimeMu.Lock()
	known := make(map[string]bool, len(m.known))
	for id, k := range m.known {
		known[id] = k
	}
	m.runtimeMu.Unlock()
	list, err := inv.Labeled(ctx)
	if err != nil {
		return nil, err
	}
	var out []*daemonv1.OrphanContainer
	for _, c := range list {
		if known[c.ServerID] {
			continue
		}
		out = append(out, &daemonv1.OrphanContainer{ContainerId: field(c.ID, 64), Name: field(c.Name, 128), ServerId: field(c.ServerID, 30)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetContainerId() < out[j].GetContainerId() })
	if len(out) > MaxOrphans {
		out = out[:MaxOrphans]
	}
	return out, nil
}

// field makes a Docker-provided value (a container ID, name or label value,
// not trusted to be short, valid UTF-8 or printable) a report field: invalid
// bytes, control and format characters become "?" (review M2: the panel
// refuses the whole NodeRuntimeReport for one unprintable field), then it is
// cut to n bytes at a code point boundary.
func field(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
