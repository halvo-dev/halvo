package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/release/releasetest"
)

// fixedNow is the fixed clock of every releasecheck test.
var fixedNow = func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) }

// notPublished is the fixture's download host before the first release.
func notPublished(context.Context, string, int64) ([]byte, error) { return nil, errNotPublished }

type fakeHost map[string][]byte

func (h fakeHost) fetch(_ context.Context, url string, limit int64) ([]byte, error) {
	b, ok := h[url]
	if !ok {
		return nil, errNotPublished
	}
	if b == nil {
		return nil, errors.New("connection refused")
	}
	if int64(len(b)) > limit {
		return nil, errors.New("too large")
	}
	return b, nil
}

// publish signs an index for channel that expires at expires (issued 30
// days earlier) and puts it with its .sigs on the host.
func (h fakeHost) publish(k *releasetest.Key, channel string, expires time.Time) {
	idx := releasetest.Index(channel, "1.0.0", expires.Add(-release.MaxIndexValidity), release.MaxIndexValidity, map[string][]byte{"1.0.0": []byte("manifest")})
	data := releasetest.Marshal(idx)
	h[channelBaseURL+channel+".json"] = data
	h[channelBaseURL+channel+".json.sigs"] = k.Sign(data)
}

// The published channel index: expired fails, within ten days warns, later
// passes silently, nothing published passes with a note, and an index that
// cannot be read or authenticated fails. No case touches the network.
//
// Task: TASK-0516 AC-03
func TestChannelIndexExpiry(t *testing.T) {
	key := releasetest.NewKey(t)
	other := releasetest.NewKey(t)
	now := fixedNow()
	cases := []struct {
		name     string
		host     func() fakeHost
		wantErr  string
		wantNote string
	}{
		{"nothing published", func() fakeHost { return fakeHost{} }, "", "note: no channel index is published yet"},
		{"valid for 20 days", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(20*24*time.Hour))
			return h
		}, "", ""},
		{"exactly ten days left", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(expiryWarning))
			return h
		}, "", ""},
		{"nine days left", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(9*24*time.Hour))
			return h
		}, "", "warning: published stable channel index expires at 2026-12-25T12:00:00Z (in 9.0 days)"},
		{"beta one hour left", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(20*24*time.Hour))
			h.publish(key, release.ChannelBeta, now.Add(time.Hour))
			return h
		}, "", "warning: published beta channel index expires at"},
		{"expired now", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now)
			return h
		}, "published stable channel index expired at 2026-12-16T12:00:00Z", ""},
		{"beta expired, stable fine", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(20*24*time.Hour))
			h.publish(key, release.ChannelBeta, now.Add(-time.Hour))
			return h
		}, "published beta channel index expired", ""},
		{"signed by another key", func() fakeHost {
			h := fakeHost{}
			h.publish(other, release.ChannelStable, now.Add(20*24*time.Hour))
			return h
		}, "published stable channel index:", ""},
		{"signatures missing", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(20*24*time.Hour))
			delete(h, channelBaseURL+"stable.json.sigs")
			return h
		}, "cannot read the signatures of the published stable channel index", ""},
		{"host unreachable", func() fakeHost {
			return fakeHost{channelBaseURL + "stable.json": nil}
		}, "cannot read the published stable channel index: connection refused", ""},
		{"stable index served as beta", func() fakeHost {
			h := fakeHost{}
			h.publish(key, release.ChannelStable, now.Add(20*24*time.Hour))
			h[channelBaseURL+"beta.json"] = h[channelBaseURL+"stable.json"]
			h[channelBaseURL+"beta.json.sigs"] = h[channelBaseURL+"stable.json.sigs"]
			return h
		}, `published beta channel index names channel "stable"`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, err := checkChannelExpiry(t.Context(), tc.host().fetch, []release.PublicKey{key.PublicKey()}, now)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want %q", err, tc.wantErr)
			}
			notes := strings.Join(info, "\n")
			if tc.wantNote == "" && notes != "" || !strings.Contains(notes, tc.wantNote) {
				t.Fatalf("notes %q, want %q", notes, tc.wantNote)
			}
		})
	}
}

// Through the whole report: a warning keeps criterion 9 passing and is
// printed; an expired index fails criterion 9.
//
// Task: TASK-0516 AC-03
func TestChannelIndexExpiryInReport(t *testing.T) {
	key := releasetest.NewKey(t)
	for _, tc := range []struct {
		name    string
		expires time.Duration
		code    int
		want    string
	}{
		{"warning", 3 * 24 * time.Hour, 0, "PASS (9) No open release blockers and release prerequisites\n  warning: published stable channel index expires at"},
		{"expired", -time.Minute, 1, "FAIL (9) No open release blockers and release prerequisites\n  published stable channel index expired at"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			h := fakeHost{}
			h.publish(key, release.ChannelStable, fixedNow().Add(tc.expires))
			f.c.fetch, f.c.keys = h.fetch, []release.PublicKey{key.PublicKey()}
			var b bytes.Buffer
			if code := printReport(&b, evaluate(f.c, f.run)); code != tc.code || !strings.Contains(b.String(), tc.want) {
				t.Fatalf("exit %d, want %d; report:\n%s", code, tc.code, b.String())
			}
		})
	}
}

// Without a fetcher or a clock the criterion fails instead of skipping.
//
// Task: TASK-0516 AC-03
func TestChannelIndexNeedsFetcher(t *testing.T) {
	f := newFixture(t)
	f.c.fetch = nil
	rows := evaluate(f.c, f.run)
	if !strings.Contains(strings.Join(rows[8].problems, "\n"), "no fetcher or clock configured") {
		t.Fatalf("criterion 9: %v", rows[8].problems)
	}
}

// A published index is never judged without keys; nothing published needs
// none.
//
// Task: TASK-0516 AC-03
func TestChannelIndexWithoutKeys(t *testing.T) {
	h := fakeHost{}
	if _, err := checkChannelExpiry(t.Context(), h.fetch, nil, fixedNow()); err != nil {
		t.Fatalf("nothing published, no keys: %v", err)
	}
	h.publish(releasetest.NewKey(t), release.ChannelStable, fixedNow().Add(20*24*time.Hour))
	if _, err := checkChannelExpiry(t.Context(), h.fetch, nil, fixedNow()); err == nil || !strings.Contains(err.Error(), "published stable channel index") {
		t.Fatalf("published index without keys: %v", err)
	}
}
