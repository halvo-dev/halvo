package server

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/ws"
)

func featureEvents(queue <-chan ws.ServerMessage) []ws.ServerFeatureDetectedFeature {
	var got []ws.ServerFeatureDetectedFeature
	for len(queue) > 0 {
		if m, ok := (<-queue).(ws.ServerFeatureDetected); ok {
			got = append(got, m.Feature)
		}
	}
	return got
}

// SPEC-0013 D11, D34, AC-03: the server's console pipeline matches only the
// ids ServerSpec.features enables and emits feature_detected once per
// feature per start; a later subscriber gets the detected set right away.
// After a daemon restart server.New replays the start's history before it
// returns (so before the API serves): that rebuilds the detected set, and a
// live line of the same start does not emit again. The next start clears
// the set. The daemon never acts on a match: state, commands and the
// container are untouched (T-E01).
// AC: SPEC-0013 AC-03
func TestFeatureDetectedOncePerStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, true)
		defer h.close()
		h.spec.Features = []daemonv1.EggFeature{daemonv1.EggFeature_EGG_FEATURE_EULA, daemonv1.EggFeature_EGG_FEATURE_PID_LIMIT, daemonv1.EggFeature(42)}
		h.send(t, "create")
		h.send(t, "start")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING {
			t.Fatal("not running")
		}
		p, _ := h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release := p.Subscribe()
		const eula = "[12:00:01] [main/WARN]: You need to agree to the EULA in order to run the server."
		h.rt.emit(eula)
		h.rt.emit("pthread_create failed (EAGAIN) for thread 'C2 CompilerThread0'")
		h.rt.emit("java.lang.UnsupportedClassVersionError: Main")
		h.rt.emit(eula)
		synctest.Wait()
		want := []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula, ws.ServerFeatureDetectedFeaturePidLimit}
		if got := featureEvents(live); !slices.Equal(got, want) {
			t.Fatal("first start", got)
		}
		release()
		_, _, late, releaseLate := p.Subscribe()
		if got := featureEvents(late); !slices.Equal(got, want) {
			t.Fatal("late subscriber", got)
		}
		releaseLate()
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.stops != 0 || h.rt.kills != 0 || h.rt.starts != 1 {
			t.Fatal("the daemon acted on a match")
		}

		// Daemon restart: New replays the history of the same start.
		h.m.Close()
		synctest.Sleep(time.Second)
		m, err := New(context.Background(), h.o)
		if err != nil {
			t.Fatal(err)
		}
		h.m = m
		p, _ = h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release = p.Subscribe() // before anything else runs
		if got := featureEvents(live); !slices.Equal(got, want) {
			t.Fatal("restart did not rebuild the detected set before New returned", got)
		}
		synctest.Wait()
		h.rt.emit(eula)
		synctest.Wait()
		if got := featureEvents(live); len(got) != 0 {
			t.Fatal("a live line of the replayed start emitted again", got)
		}
		release()

		// The next start clears the set and re-arms every enabled id.
		h.send(t, "stop")
		synctest.Sleep(time.Second)
		h.send(t, "start")
		if h.state(t) != daemonv1.ServerState_SERVER_STATE_RUNNING || h.rt.starts != 2 {
			t.Fatal("second start", h.state(t), h.rt.starts)
		}
		p, _ = h.m.Pipeline(h.spec.GetServerId())
		_, _, live, release = p.Subscribe()
		defer release()
		if got := featureEvents(live); len(got) != 0 {
			t.Fatal("the next start kept the old set", got)
		}
		h.rt.emit(eula)
		h.rt.emit(eula)
		synctest.Wait()
		if got := featureEvents(live); !slices.Equal(got, []ws.ServerFeatureDetectedFeature{ws.ServerFeatureDetectedFeatureEula}) {
			t.Fatal("second start", got)
		}
	})
}
