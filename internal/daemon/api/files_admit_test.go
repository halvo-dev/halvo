package api

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/halvo/halvo/internal/daemon/console"
	"github.com/halvo/halvo/internal/shared/tokens"
)

func admitClaims(server string, id int, expires time.Time) tokens.DataPathClaims {
	return tokens.DataPathClaims{ID: "jti-" + strconv.Itoa(id), ServerID: server, ExpiresAt: expires}
}

func mustAdmit(t testing.TB, f *Files, c tokens.DataPathClaims) {
	t.Helper()
	release, ok := f.admit(c, "192.0.2.1")
	if !ok {
		t.Fatalf("admit %s refused", c.ID)
	}
	release()
}

// DAEMON-04: expired per-jti buckets are pruned with a fixed amount of work
// per admission instead of a scan of every live bucket, and they are all
// gone after enough admissions.
func TestAdmitPrunesExpiredBucketsWithBoundedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &Files{}
		f.init()
		const expired = 3 * MaxLiveTokensPerServer
		short := time.Now().Add(time.Minute)
		for i := range expired {
			mustAdmit(t, f, admitClaims("srv-"+strconv.Itoa(i%4), i, short))
		}
		synctest.Sleep(time.Minute + tokens.DataPathLeeway + time.Second)
		live := admitClaims("srv-live", -1, time.Now().Add(10*time.Minute))
		before := len(f.buckets)
		mustAdmit(t, f, live)
		if removed := before + 1 - len(f.buckets); removed > jtiPruneBudget {
			t.Fatalf("one admission pruned %d buckets, budget %d", removed, jtiPruneBudget)
		}
		for range expired/jtiPruneBudget + 1 {
			release, _ := f.admit(live, "192.0.2.1")
			if release != nil {
				release()
			}
		}
		if len(f.buckets) != 1 || len(f.expiry) != 1 || len(f.serverTokens) != 1 {
			t.Fatalf("after pruning: %d buckets, %d heap entries, %d servers", len(f.buckets), len(f.expiry), len(f.serverTokens))
		}
	})
}

// DAEMON-04: the live buckets per server are bounded; a full server neither
// loses the throttling state of its live tokens nor blocks another server.
func TestAdmitBoundsLiveTokensPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &Files{}
		f.init()
		exp := time.Now().Add(10 * time.Minute)
		for i := range MaxLiveTokensPerServer {
			mustAdmit(t, f, admitClaims("srv-a", i, exp))
		}
		if _, ok := f.admit(admitClaims("srv-a", MaxLiveTokensPerServer, exp), "192.0.2.1"); ok {
			t.Fatal("a new token beyond the per-server bound was admitted")
		}
		mustAdmit(t, f, admitClaims("srv-a", 0, exp))
		mustAdmit(t, f, admitClaims("srv-b", 1<<20+1, exp))
		// The live token keeps its rate state: its burst is not reset.
		hot := admitClaims("srv-b", 1<<20, exp)
		for range TokenBurst {
			mustAdmit(t, f, hot)
		}
		if _, ok := f.admit(hot, "192.0.2.1"); ok {
			t.Fatal("burst exceeded")
		}
		// Once the old tokens expire the server admits new ones again.
		synctest.Sleep(10*time.Minute + tokens.DataPathLeeway + time.Second)
		next := admitClaims("srv-a", MaxLiveTokensPerServer+1, time.Now().Add(10*time.Minute))
		for range MaxLiveTokensPerServer/jtiPruneBudget + 1 {
			if release, ok := f.admit(next, "192.0.2.1"); ok {
				release()
				return
			}
		}
		t.Fatal("server stayed full after its tokens expired")
	})
}

// BenchmarkAdmitManyLiveTokens measures one admission of an existing token
// while 64 000 other tokens are live (DAEMON-04).
func BenchmarkAdmitManyLiveTokens(b *testing.B) {
	f := &Files{}
	f.init()
	exp := time.Now().Add(time.Hour)
	for i := range 64000 {
		mustAdmit(b, f, admitClaims("srv-"+strconv.Itoa(i%64), i, exp))
	}
	c := admitClaims("srv-0", 0, exp)
	for b.Loop() {
		f.mu.Lock()
		f.buckets[c.ID].bucket = newTestBucket(time.Now())
		f.mu.Unlock()
		release, ok := f.admit(c, "192.0.2.1")
		if !ok {
			b.Fatal("refused")
		}
		release()
	}
}

func newTestBucket(now time.Time) console.Bucket {
	return console.NewBucket(TokenRate, TokenBurst, now)
}
