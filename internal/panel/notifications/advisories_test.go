package notifications_test

import (
	"context"
	"testing"

	"github.com/halvo/halvo/internal/panel/notifications"
)

const runcAdvisories = `[{"id":"CVE-2025-31133","severity":"high","matches":[{"component":"runc","installed":"1.2.5","fixed":"1.2.8"}]},
 {"id":"CVE-2025-52565","severity":"high","matches":[{"component":"runc","installed":"1.2.5","fixed":"1.2.8"}]}]`

// SPEC-0012 D54 (S-14, ADR-0030): a node that matches a runtime advisory
// notifies the admins holding admin.nodes.read on it once per advisory set,
// and shows one critical, not dismissible banner until it is fixed; several
// nodes aggregate into one banner with the count.
func TestRuntimeVulnerableNotificationAndBanner(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	nodeAdmin := w.p.CreateUser("nodeadmin", false)
	otherAdmin := w.p.CreateUser("otheradmin", false)
	other := w.p.EnrollNode("node-b")
	w.role(nodeAdmin, []string{w.node}, "admin.nodes.read")
	w.role(otherAdmin, []string{other.NodeID}, "admin.nodes.read")
	w.exec(`UPDATE infra.nodes SET runtime_advisories = $2::jsonb, advisory_list = 'verified' WHERE id = $1`, w.node, runcAdvisories)
	evaluate := func() {
		t.Helper()
		for range 2 {
			if err := w.p.App.InApp.Evaluate(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	evaluate()
	got := w.recipients(notifications.NodeRuntimeVulnerable)
	if len(got) != 2 || !got[w.root.ID] || !got[nodeAdmin.ID] || got[otherAdmin.ID] {
		t.Fatalf("node_runtime_vulnerable recipients %v", got)
	}
	cookie := w.p.Login(nodeAdmin)
	found := false
	for _, n := range w.list(cookie, "").Data {
		if n.Kind == "node_runtime_vulnerable" {
			if n.Link == nil || *n.Link != "/admin/nodes/"+w.node || n.Params["node_name"] != "node-a" || n.Params["advisories"] != "CVE-2025-31133, CVE-2025-52565" {
				t.Fatalf("notification %+v", n)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("the node admin has no node_runtime_vulnerable notification")
	}
	// A newly listed advisory notifies again; the same set does not.
	w.exec(`UPDATE infra.nodes SET runtime_advisories = runtime_advisories || '[{"id":"CVE-2025-52881","severity":"high","matches":[{"component":"runc","installed":"1.2.5","fixed":"1.2.8"}]}]'::jsonb WHERE id = $1`, w.node)
	evaluate()
	var rows int
	if err := w.p.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications.notifications WHERE kind = 'node_runtime_vulnerable' AND user_id = $1`, nodeAdmin.ID).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("notifications after a new advisory: %d %v", rows, err)
	}

	banner := func(cookie string) *bannerJSON {
		for _, b := range w.banners(cookie) {
			if b.Kind != nil && *b.Kind == "node_runtime_vulnerable" {
				return &b
			}
		}
		return nil
	}
	b := banner(cookie)
	if b == nil || b.ID != "system-node_runtime_vulnerable-"+w.node || b.Severity != "critical" || b.Dismissible {
		t.Fatalf("node admin banner %+v", b)
	}
	if b := banner(w.p.Login(otherAdmin)); b != nil {
		t.Fatalf("an admin without the node sees %+v", b)
	}
	// Two vulnerable nodes: one aggregated banner for root.
	w.exec(`UPDATE infra.nodes SET runtime_advisories = $2::jsonb, advisory_list = 'verified' WHERE id = $1`, other.NodeID, runcAdvisories)
	if b := banner(w.admin); b == nil || b.ID != "system-node_runtime_vulnerable" {
		t.Fatalf("aggregated banner %+v", b)
	}
	// Fixed on both hosts: no banner.
	w.exec(`UPDATE infra.nodes SET runtime_advisories = '[]'::jsonb`)
	if b := banner(w.admin); b != nil {
		t.Fatalf("banner after the fix %+v", b)
	}
}
