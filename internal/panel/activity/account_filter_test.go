package activity_test

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	genactivity "github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

const accountActivity = "/api/client/account/activity"

// grant gives u a role with one admin permission and returns a new session
// (a role change ends the old ones).
func (w *visWorld) grant(u paneltest.User, p permissions.Permission) string {
	w.t.Helper()
	name, root := string(p), paneltest.Subject(w.root)
	role, err := w.p.App.Roles.Create(context.Background(), root, authz.RoleInput{Name: &name, Permissions: &[]string{string(p)}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.p.App.Roles.AssignRoles(context.Background(), root, u.ID, []string{role.ID}); err != nil {
		w.t.Fatal(err)
	}
	return w.p.Login(u)
}

// seedFilters records, for the member, rounds of events that differ in name
// and address, with ties of occurred_at, in both branches of the query, and
// events of the same names and addresses that the member may not see.
func (w *visWorld) seedFilters() {
	t := w.t
	me := genactivity.Actor{Kind: genactivity.UserActor, ID: w.member.ID}
	other := genactivity.Actor{Kind: genactivity.UserActor, ID: w.root.ID}
	aboutMe := []genactivity.Subject{{Type: "user", ID: w.member.ID}}
	v4, v6 := netip.MustParseAddr("192.0.2.77"), netip.MustParseAddr("2001:db8::77")
	base := w.p.Clock.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	var evs []genactivity.Event
	for i := range 5 {
		at := base.Add(time.Duration(i) * time.Second)
		evs = append(evs,
			genactivity.Event{OccurredAt: at, Name: genactivity.ServerSettingsRename, Actor: me, ServerID: w.srv, IP: v4,
				Properties: props(t, genactivity.ServerSettingsRenameProperties{OldName: "a", NewName: "b"})},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordChange, Actor: me, Subjects: aboutMe, IP: v4, Properties: map[string]any{}},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordChange, Actor: me, Subjects: aboutMe, IP: v6, Properties: map[string]any{}},
			// Another user's event about the member: visible, its IP is not.
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordReset, Actor: other, Subjects: aboutMe, IP: v6, Properties: map[string]any{}},
			// Never in the member's list.
			genactivity.Event{OccurredAt: at, Name: genactivity.AuthLoginFailed, Actor: me, Subjects: aboutMe, IP: v4,
				Properties: props(t, genactivity.AuthLoginFailedProperties{Reason: "bad_password"})},
			genactivity.Event{OccurredAt: at, Name: genactivity.AdminServerSuspend, Actor: me, IP: v4,
				Subjects: []genactivity.Subject{{Type: "server", ID: w.srv}}, Properties: map[string]any{}},
			genactivity.Event{OccurredAt: at, Name: genactivity.AccountPasswordChange, Actor: other, IP: v4,
				Subjects: []genactivity.Subject{{Type: "user", ID: w.root.ID}}, Properties: map[string]any{}},
		)
	}
	w.record(evs...)
}

// pages follows the cursors of the filtered account list. Every page but the
// last must be full: the filters apply before the page is cut.
func (w *visWorld) pages(cookie string, filter url.Values, limit string) []int64 {
	w.t.Helper()
	q := url.Values{"limit": {limit}}
	for k, v := range filter {
		q[k] = v
	}
	var got []int64
	for range 100 {
		l, _ := w.get(cookie, accountActivity+"?"+q.Encode(), http.StatusOK)
		for _, e := range l.Data {
			got = append(got, e.ID)
		}
		if l.NextCursor == nil {
			return got
		}
		if want := map[string]int{"1": 1, "2": 2, "3": 3}[limit]; len(l.Data) != want {
			w.t.Fatalf("%v: a page of %d with a next cursor, want %d", filter, len(l.Data), want)
		}
		q.Set("cursor", *l.NextCursor)
	}
	w.t.Fatalf("%v: paging does not end", filter)
	return nil
}

// Event and IP filters combine with AND, apply before pagination and never
// widen the list: paging through a filtered list returns exactly the
// matching events of the unfiltered one, once and in order.
// Task: TASK-0540 AC-03
func TestAccountActivityFilters(t *testing.T) {
	w := newVisWorld(t)
	w.seedFilters()
	w.memberCk = w.grant(w.member, permissions.AdminActivityIps)
	all, _ := w.get(w.memberCk, accountActivity+"?limit=100", http.StatusOK)
	if all.NextCursor != nil {
		t.Fatal("the unfiltered list must fit one page")
	}
	for _, tc := range []struct {
		name, event, ip string
		canonical       string
		want            int
	}{
		{"event", "account:password.change", "", "", 10},
		{"event of the subject branch", "account:password.reset", "", "", 5},
		{"IPv4", "", "192.0.2.77", "192.0.2.77", 10},
		{"IPv4-mapped IPv6", "", "::ffff:192.0.2.77", "192.0.2.77", 10},
		{"IPv6", "", "2001:db8::77", "2001:db8::77", 10},
		{"IPv6 in full, upper case", "", "2001:0DB8:0000:0000:0000:0000:0000:0077", "2001:db8::77", 10},
		{"event and IP", "account:password.change", "192.0.2.77", "192.0.2.77", 5},
		{"event and IP without a match", "account:password.reset", "192.0.2.77", "192.0.2.77", 0},
		{"unknown address", "", "192.0.2.78", "192.0.2.78", 0},
		{"failed logins stay hidden", "auth:login.failed", "", "", 0},
		{"audit events stay hidden", "admin:server.suspend", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filter := url.Values{}
			if tc.event != "" {
				filter.Set("event", tc.event)
			}
			if tc.ip != "" {
				filter.Set("ip", tc.ip)
			}
			var want []int64
			for _, e := range all.Data {
				if (tc.event == "" || e.Event == tc.event) && (tc.ip == "" || e.IP != nil && *e.IP == tc.canonical) {
					want = append(want, e.ID)
				}
			}
			if len(want) != tc.want {
				t.Fatalf("the unfiltered list has %d matches, want %d", len(want), tc.want)
			}
			for _, limit := range []string{"1", "2", "3"} {
				if got := w.pages(w.memberCk, filter, limit); !slices.Equal(got, want) {
					t.Errorf("limit %s: %v, want %v", limit, got, want)
				}
			}
		})
	}
	for _, q := range []string{
		"event=account:nope", "event=halvo:webhook.test", "event=", "ip=", "ip=x", "ip=192.0.2", "ip=192.0.2.0/24", "ip=192.0.2.77:80",
		"ip=fe80::1%25eth0", "ip=" + strings.Repeat("0", 46), "ip=192.0.2.77&cursor=x",
	} {
		if _, body := w.get(w.memberCk, accountActivity+"?"+q, http.StatusUnprocessableEntity); !strings.Contains(body, "validation_failed") {
			t.Errorf("%s: %s", q, body)
		}
	}
}

// Without admin.activity.ips the IP filter is refused before anything is
// read or parsed (D4): the answer is the same for an address of a hidden
// event, of an own event, for one nobody used and for no address at all, with
// any other parameter, so it tells nothing about stored addresses.
// admin.audit.read does not include it.
// Task: TASK-0540 AC-03
func TestAccountActivityIPFilterRefused(t *testing.T) {
	w := newVisWorld(t)
	w.seedFilters()
	w.readerCk = w.grant(w.reader, permissions.AdminAuditRead)
	// The hidden address: the reset by root is listed without its IP.
	l, body := w.get(w.memberCk, accountActivity+"?event=account:password.reset&limit=1", http.StatusOK)
	if len(l.Data) != 1 || l.Data[0].IP != nil || l.NextCursor == nil || strings.Contains(body, "2001:db8::77") {
		t.Fatalf("event filter without admin.activity.ips: %s", body)
	}
	cursor := "&cursor=" + url.QueryEscape(*l.NextCursor)
	for who, cookie := range map[string]string{"member": w.memberCk, "owner": w.ownerCk, "audit reader": w.readerCk} {
		first := ""
		for _, q := range []string{
			"ip=2001:db8::77", "ip=192.0.2.77", "ip=192.0.2.10", "ip=203.0.113.200", "ip=not-an-address", "ip=",
			"ip=2001:db8::77&event=account:password.reset", "ip=203.0.113.200&event=account:password.reset",
			"ip=2001:db8::77&event=account:nope", "ip=2001:db8::77&limit=1", "ip=2001:db8::77&limit=0",
			"ip=2001:db8::77" + cursor, "ip=203.0.113.200" + cursor, "ip=2001:db8::77&cursor=x",
		} {
			res := w.p.Do(paneltest.Request{Method: http.MethodGet, Path: accountActivity + "?" + q, Cookie: cookie})
			if res.Status != http.StatusForbidden || res.Code() != "forbidden" {
				t.Fatalf("%s, %s: %d %s, want 403 forbidden", who, q, res.Status, res.Body)
			}
			got := string(res.Body)
			if first == "" {
				first = got
			}
			if got != first {
				t.Errorf("%s, %s: the refusal differs: %s, want %s", who, q, got, first)
			}
		}
	}
}

// Server and admin activity have no IP filter in the contract: an ip
// parameter changes nothing there, so it is no way around the refusal.
// Task: TASK-0540 AC-03
func TestOtherActivityReadsIgnoreIP(t *testing.T) {
	w := newVisWorld(t)
	server := "/api/client/servers/" + w.srv + "/activity"
	for _, tc := range []struct{ cookie, path string }{{w.ownerCk, server}, {w.rootCk, server}, {w.rootCk, "/api/application/activity"}} {
		_, want := w.get(tc.cookie, tc.path, http.StatusOK)
		for _, ip := range []string{"192.0.2.10", "203.0.113.200", "x"} {
			if _, got := w.get(tc.cookie, tc.path+"?ip="+ip, http.StatusOK); got != want {
				t.Errorf("%s?ip=%s changes the answer: %s", tc.path, ip, got)
			}
		}
	}
}
