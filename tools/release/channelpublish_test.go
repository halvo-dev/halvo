package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

func publicationIndex(k *releasetest.Key, issued time.Time, latest string, versions ...string) publicationPair {
	idx := release.ChannelIndex{Schema: 1, Channel: "stable", Latest: latest, IssuedAt: issued, ExpiresAt: issued.Add(30 * 24 * time.Hour)}
	for _, version := range versions {
		idx.Releases = append(idx.Releases, release.IndexRelease{Version: version, ManifestSHA256: strings.Repeat("a", 64)})
	}
	b := releasetest.Marshal(idx)
	return publicationPair{b, k.Sign(b)}
}

// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestDecideChannel(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	now := time.Now().UTC().Truncate(time.Second)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()}, release.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	old := publicationIndex(k, now.Add(-time.Hour), "1.1.0", "1.1.0")
	next := publicationIndex(k, now, "1.2.0", "1.1.0", "1.2.0")
	for _, tc := range []struct {
		name          string
		next, current publicationPair
		upload, fail  bool
	}{
		{"first", old, publicationPair{}, true, false},
		{"newer", next, old, true, false},
		{"identical", next, next, false, false},
		{"older draft after newer", old, next, false, true},
		{"same timestamp different content", publicationIndex(k, now, "1.3.0", "1.1.0", "1.2.0", "1.3.0"), next, false, true},
		{"new timestamp drops newer release", publicationIndex(k, now.Add(time.Second), "1.1.0", "1.1.0"), next, false, true},
		{"drops history", publicationIndex(k, now.Add(time.Second), "1.3.0", "1.2.0", "1.3.0"), next, false, true},
		{"latest regresses with retained history", publicationIndex(k, now.Add(time.Second), "1.1.0", "1.1.0", "1.2.0"), next, false, true},
		{"expired current keeps watermark", next, publicationIndex(k, now.Add(-40*24*time.Hour), "1.1.0", "1.1.0"), true, false},
		{"expired candidate", publicationIndex(k, now.Add(-40*24*time.Hour), "1.1.0", "1.1.0"), publicationPair{}, false, true},
		{"unsigned current", next, publicationPair{Data: old.Data}, false, true},
		{"mismatched current", next, publicationPair{Data: old.Data, Sigs: next.Sigs}, false, true},
		{"mismatched candidate", publicationPair{Data: next.Data, Sigs: old.Sigs}, old, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decideChannel(v, tc.next, tc.current, "stable")
			if got != tc.upload || (err != nil) != tc.fail {
				t.Fatalf("got upload=%v err=%v", got, err)
			}
		})
	}
	idx, err := release.ParseChannelIndex(next.Data)
	if err != nil {
		t.Fatal(err)
	}
	idx.IssuedAt = now.Add(time.Second)
	idx.Releases[0].ManifestSHA256 = strings.Repeat("b", 64)
	b := releasetest.Marshal(idx)
	if _, err := decideChannel(v, publicationPair{b, k.Sign(b)}, next, "stable"); err == nil {
		t.Fatal("changed manifest binding accepted")
	}
	if _, err := decideChannel(v, next, publicationPair{}, "beta"); err == nil {
		t.Fatal("wrong channel accepted")
	}
}

// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestDecideSharedAdvisories(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	now := time.Now().UTC().Truncate(time.Second)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	pair := func(at time.Time) publicationPair { d, s := advisoryList(t, k, at); return publicationPair{d, s} }
	old, next := pair(now.Add(-time.Hour)), pair(now)
	conflict := release.RuntimeAdvisories{Schema: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour), Advisories: []release.RuntimeAdvisory{}}
	b := releasetest.Marshal(conflict)
	for _, tc := range []struct {
		name          string
		next, current publicationPair
		upload, fail  bool
	}{
		{"first", next, publicationPair{}, true, false},
		{"newer", next, old, true, false},
		{"older keeps current", old, next, false, false},
		{"same keeps current", next, next, false, false},
		{"equal conflict keeps current", publicationPair{b, k.Sign(b)}, next, false, false},
		{"expired current", next, pair(now.Add(-40 * 24 * time.Hour)), true, false},
		{"invalid current", next, publicationPair{Data: old.Data}, false, true},
		{"invalid candidate", publicationPair{Data: next.Data}, old, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decideSharedAdvisories(v, tc.next, tc.current)
			if got != tc.upload || (err != nil) != tc.fail {
				t.Fatalf("upload=%v err=%v", got, err)
			}
		})
	}
}

type memoryPublication struct {
	pairs   map[string]publicationPair
	writes  []string
	public  int
	hook    func()
	corrupt string
	fail    string
}

func (m *memoryPublication) Retain(string, publicationPair) error { return nil }

func (m *memoryPublication) Read(_ context.Context, name string) (publicationPair, error) {
	p := m.pairs[name]
	if m.public > 0 && m.corrupt == name {
		p.Sigs = []byte("damaged")
	}
	return p, nil
}

func (m *memoryPublication) MakePublic(context.Context) error {
	m.public++
	return nil
}

func (m *memoryPublication) Upload(_ context.Context, name string, p publicationPair) error {
	m.writes = append(m.writes, name)
	if m.fail == name {
		return errors.New("transport failed")
	}
	m.pairs[name] = publicationPair{p.Data, m.pairs[name].Sigs}
	if m.hook != nil {
		m.hook()
	}
	m.writes = append(m.writes, name+".sigs")
	if m.fail == name+".sigs" {
		return errors.New("signature transport failed")
	}
	m.pairs[name] = p
	return nil
}

// The mutex models GitHub's job concurrency gate, whose exact non-canceling
// global configuration is independently enforced by TestWorkflowCheckRefuses.
// Start the second publisher while the first is paused between its data
// and signature uploads: the gate keeps it from reading an incomplete pair.
// Task: TASK-0340 AC-01
// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestPublicationInterleaving(t *testing.T) {
	t.Parallel()
	for _, newerFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "old then new both succeed", true: "new then old refuses stale draft"}[newerFirst], func(t *testing.T) {
			k := releasetest.NewKey(t)
			v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Truncate(time.Second)
			old := publicationIndex(k, now.Add(-time.Hour), "1.1.0", "1.1.0")
			next := publicationIndex(k, now, "1.2.0", "1.1.0", "1.2.0")
			ad, as := advisoryList(t, k, now)
			adv := publicationPair{ad, as}
			first, second := old, next
			if newerFirst {
				first, second = next, old
			}
			started, queued := make(chan struct{}), make(chan struct{})
			m := &memoryPublication{pairs: map[string]publicationPair{}}
			m.hook = func() { close(started); <-queued; m.hook = nil }
			var gate sync.Mutex
			results := make(chan error, 2)
			go func() {
				gate.Lock()
				defer gate.Unlock()
				results <- publishChannel(t.Context(), m, v, "stable", first, adv, io.Discard)
			}()
			go func() {
				<-started
				close(queued)
				gate.Lock()
				defer gate.Unlock()
				results <- publishChannel(t.Context(), m, v, "stable", second, adv, io.Discard)
			}()
			a, b := <-results, <-results
			if a != nil || (b != nil) != newerFirst {
				t.Fatalf("publisher results: %v / %v", a, b)
			}
			if !reflect.DeepEqual(m.pairs["stable.json"], next) {
				t.Fatal("older publisher replaced newer pair")
			}
			if _, err := v.VerifyIndex(m.pairs["stable.json"].Data, m.pairs["stable.json"].Sigs, release.IndexCheck{Channel: "stable"}); err != nil {
				t.Fatal(err)
			}
			if _, err := v.VerifyRuntimeAdvisories(m.pairs["advisories-runtime.json"].Data, m.pairs["advisories-runtime.json"].Sigs, time.Time{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestPublicationPreflightAndReadback(t *testing.T) {
	t.Parallel()
	k := releasetest.NewKey(t)
	v, err := release.NewVerifier([]release.PublicKey{k.PublicKey()})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	idx := publicationIndex(k, now, "1.1.0", "1.1.0")
	d, s := advisoryList(t, k, now)
	adv := publicationPair{d, s}
	for _, name := range []string{"stable.json", "advisories-runtime.json"} {
		m := &memoryPublication{pairs: map[string]publicationPair{}, corrupt: name}
		if err := publishChannel(t.Context(), m, v, "stable", idx, adv, io.Discard); err == nil || !strings.Contains(err.Error(), "readback") {
			t.Fatalf("corrupt %s: %v", name, err)
		}
		m = &memoryPublication{pairs: map[string]publicationPair{}, fail: name}
		if err := publishChannel(t.Context(), m, v, "stable", idx, adv, io.Discard); err == nil {
			t.Fatal("upload error ignored")
		}
		m = &memoryPublication{pairs: map[string]publicationPair{}, fail: name + ".sigs"}
		if err := publishChannel(t.Context(), m, v, "stable", idx, adv, io.Discard); err == nil {
			t.Fatal("signature upload error ignored")
		}
	}
	m := &memoryPublication{pairs: map[string]publicationPair{"advisories-runtime.json": {Data: d}}}
	if err := publishChannel(t.Context(), m, v, "stable", idx, adv, io.Discard); err == nil || m.public != 0 || len(m.writes) != 0 {
		t.Fatalf("invalid current mutated shared state: %v", err)
	}
	// An older advisory is kept byte for byte, and still re-downloaded.
	olderData, olderSigs := advisoryList(t, k, now.Add(-time.Hour))
	m = &memoryPublication{pairs: map[string]publicationPair{"advisories-runtime.json": adv}}
	if err := publishChannel(t.Context(), m, v, "stable", idx, publicationPair{olderData, olderSigs}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.writes, []string{"stable.json", "stable.json.sigs"}) {
		t.Fatal(m.writes)
	}
}

// Exercise the real gh adapter: both recovery files must exist before even
// the data upload, the signature goes second, and readback downloads both.
// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestGHPublicationPairs(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{0, 1, 2} {
		dir := t.TempDir()
		g := &ghPublication{repo: "halvo-dev/halvo", work: dir, assets: map[string]bool{}}
		pair := publicationPair{[]byte("data"), []byte("signature")}
		calls := 0
		g.run = func(_ context.Context, args ...string) ([]byte, error) {
			calls++
			for _, n := range []string{"stable.json", "stable.json.sigs"} {
				if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
					t.Fatal(err)
				}
			}
			want := filepath.Join(dir, "stable.json")
			if calls == 2 {
				want += ".sigs"
			}
			if args[len(args)-1] != want {
				t.Fatal(args)
			}
			if calls == failAt {
				return nil, errors.New("offline")
			}
			return nil, nil
		}
		err := g.Upload(t.Context(), "stable.json", pair)
		if (err != nil) != (failAt != 0) || len(g.repairs) != 1 {
			t.Fatalf("failAt %d: %v repairs=%v", failAt, err, g.repairs)
		}
		if !strings.Contains(g.repairs[0], ".json.sigs") {
			t.Fatal(g.repairs)
		}
	}
	g := &ghPublication{work: t.TempDir(), assets: map[string]bool{"stable.json": true}}
	if _, err := g.Read(t.Context(), "stable.json"); err == nil {
		t.Fatal("incomplete pair accepted")
	}
	g.assets["stable.json.sigs"] = true
	g.run = func(_ context.Context, args ...string) ([]byte, error) {
		var dir string
		for i, arg := range args {
			if arg == "--dir" {
				dir = args[i+1]
			}
		}
		if !strings.Contains(strings.Join(args, " "), "--pattern stable.json --pattern stable.json.sigs") {
			t.Fatal(args)
		}
		if err := os.WriteFile(filepath.Join(dir, "stable.json"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stable.json.sigs"), []byte("signature"), 0o600); err != nil {
			t.Fatal(err)
		}
		return nil, nil
	}
	p, err := g.Read(t.Context(), "stable.json")
	if err != nil || string(p.Data) != "data" || string(p.Sigs) != "signature" {
		t.Fatalf("read pair %+v: %v", p, err)
	}
}

// Latest's read and edit use the same locked transport as the signed pairs;
// a listing error is never interpreted as an empty repository.
// Task: TASK-0340 AC-01
// Task: TASK-0340 AC-02
// Task: TASK-0340 AC-03
func TestGHPublicationLatest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version, latest, want string
	}{
		{"1.1.0", "v1.2.0", "--latest=false"},
		{"1.3.0", "v1.2.0", "--latest=true"},
		{"1.3.0-beta.1", "v1.2.0", "--latest=false"},
		{"1.0.0", "", "--latest=true"},
	} {
		g := &ghPublication{repo: "halvo-dev/halvo", version: tc.version, target: "commit", channelsExist: true, notes: "notes.md"}
		calls := 0
		g.run = func(_ context.Context, args ...string) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(`[{"tagName":"` + tc.latest + `","isLatest":true}]`), nil
			}
			if args[len(args)-1] != tc.want {
				t.Fatal(args)
			}
			return nil, nil
		}
		if err := g.MakePublic(t.Context()); err != nil || calls != 2 {
			t.Fatalf("%s: %v calls=%d", tc.version, err, calls)
		}
	}
	g := &ghPublication{}
	calls := 0
	g.run = func(context.Context, ...string) ([]byte, error) { calls++; return nil, errors.New("API unavailable") }
	if err := g.MakePublic(t.Context()); err == nil || calls != 1 {
		t.Fatalf("failed listing changed Latest: %v calls=%d", err, calls)
	}
}
