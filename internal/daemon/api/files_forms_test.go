package api

import (
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// Eight addresses have as many download forms open as the node reads at a time,
// and send no body. Everybody else still downloads, from another address and
// from one of them, and so does everybody when they open the forms again.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestAttackSlowForms(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := newTransfers(t)
		defer drainBubble()
		slow := func(from net.IP) net.Conn {
			c := x.pipe.raw(from)
			t.Cleanup(func() { _ = c.Close() })
			go func() {
				_, _ = io.WriteString(c, rawRequest(http.MethodPost, "/api/servers/"+x.serverID+"/fs/download", map[string]string{"Content-Type": formContent, "Content-Length": "100"}, "token="))
			}()
			synctest.Wait()
			return c
		}
		attacker := func(i byte) net.IP { return net.IPv4(203, 0, 113, i) }
		var forms []net.Conn
		for i := range byte(PreParsePerNode) {
			forms = append(forms, slow(attacker(i/PreParsePerIP)))
		}
		if n, _, _, _ := x.files.Active(); n != PreParsePerNode {
			t.Fatalf("%d forms, want %d", n, PreParsePerNode)
		}
		user, server := ids.New(ids.User), ids.New(ids.Server)
		for _, from := range []struct {
			name string
			ip   net.IP
		}{{"another address", otherIP}, {"one of the eight", attacker(3)}} {
			for name, request := range map[string]*http.Request{
				"download":         x.download(user, server, "a.txt"),
				"archive":          x.archive(user, server, "a.txt"),
				"download session": x.request(http.MethodPost, server, "/download-sessions", "", sessionForm(x.read(user, server), "a.txt")),
				"link":             x.link(linkGet, user, server, "a.txt"),
			} {
				res, err := x.client(from.ip).Do(request)
				if err != nil {
					t.Fatal(err)
				}
				_ = res.Body.Close()
				if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusSeeOther {
					t.Errorf("%s from %s: %d", name, from.name, res.StatusCode)
				}
				slow(attacker(1))
			}
		}
		start := time.Now()
		if res := readRaw(t, forms[0]); res.StatusCode != http.StatusTooManyRequests || time.Since(start) != 0 {
			t.Errorf("the oldest form: %d after %v", res.StatusCode, time.Since(start))
		}
	})
}

// A new form ends one of its own address if this has as many as it may, and
// otherwise, when the node has, one of the address with the most. So does a link,
// which has one of the same places while the node looks up its token. Nothing
// ends a link.
//
// Task: TASK-0738 AC-01 (S-08, S-09)
func TestPlacesOfForms(t *testing.T) {
	for _, tc := range []struct {
		name    string
		links   map[string]int // older than the forms
		have    map[string]int // forms
		from    string
		link    bool   // the new request
		of      string // whose oldest form ends
		refused bool
	}{
		{name: "places are free", have: map[string]int{"a": 7, "b": 8}, from: "a"},
		{name: "the address has all of its places", have: map[string]int{"a": 8, "b": 8}, from: "a", of: "a"},
		{name: "the node has no place left", have: map[string]int{"a": 1, "b": 7, "c": 8, "d": 8, "e": 8, "f": 8, "g": 8, "h": 8, "i": 8}, from: "a", of: "c"},
		{name: "the same for a new address", have: map[string]int{"b": 8, "c": 8, "d": 8, "e": 8, "f": 8, "g": 8, "h": 8, "i": 8}, from: "a", of: "b"},
		{name: "a link of the address stays", links: map[string]int{"a": 1}, have: map[string]int{"a": 7}, from: "a", of: "a"},
		{name: "the address has only links", links: map[string]int{"a": 8}, have: map[string]int{"b": 8}, from: "a", refused: true},
		{name: "the address with the most has only links", links: map[string]int{"b": 8}, have: map[string]int{"c": 7, "d": 7, "e": 7, "f": 7, "g": 7, "h": 7, "i": 7, "j": 7}, from: "a", of: "c"},
		{name: "the node has only links", links: map[string]int{"b": 8, "c": 8, "d": 8, "e": 8, "f": 8, "g": 8, "h": 8, "i": 8}, from: "a", refused: true},
		{name: "a new link, the address has all of its places", have: map[string]int{"a": 8, "b": 8}, from: "a", link: true, of: "a"},
		{name: "a new link, the node has no place left", have: map[string]int{"b": 8, "c": 8, "d": 8, "e": 8, "f": 8, "g": 8, "h": 8, "i": 8}, from: "a", link: true, of: "b"},
		{name: "a new link, the address has only links", links: map[string]int{"a": 8}, have: map[string]int{"b": 8}, from: "a", link: true, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &Files{}
			oldest, total := map[string]<-chan struct{}{}, 0
			addresses := []string{"b", "c", "d", "e", "f", "g", "h", "i", "j", "a"}
			for _, address := range addresses {
				for range tc.links[address] {
					if _, ok := f.linkPlace(address); !ok {
						t.Fatal("no place for a link of", address)
					}
					total++
				}
			}
			for _, address := range addresses {
				for i := range tc.have[address] {
					lost, _, ok := f.formPlace(address)
					if !ok {
						t.Fatal("no place for a form of", address)
					}
					total++
					if i == 0 {
						oldest[address] = lost
					}
				}
			}
			var done func()
			var ok bool
			if tc.link {
				done, ok = f.linkPlace(tc.from)
			} else {
				_, done, ok = f.formPlace(tc.from)
			}
			if ok == tc.refused {
				t.Errorf("a place: %t", ok)
			}
			for address, lost := range oldest {
				select {
				case <-lost:
					if address != tc.of {
						t.Errorf("a form of %s has ended", address)
					}
				default:
					if address == tc.of {
						t.Errorf("no form of %s has ended", address)
					}
				}
			}
			links := 0
			for _, w := range f.forms {
				if w.lost == nil {
					links++
				}
			}
			for _, n := range tc.links {
				links -= n
			}
			if tc.link && ok {
				links--
			}
			if links != 0 {
				t.Errorf("%d links too many", links)
			}
			want := total + 1
			if tc.of != "" || tc.refused {
				want = total
			}
			if len(f.forms) != want {
				t.Errorf("%d forms, want %d", len(f.forms), want)
			}
			if tc.refused {
				return
			}
			done()
			if done(); len(f.forms) != want-1 { // a link calls it twice
				t.Errorf("%d forms after the end, want %d", len(f.forms), want-1)
			}
		})
	}
}
