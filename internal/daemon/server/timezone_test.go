package server

import (
	"testing"
	"testing/synctest"
)

// A server starts in its own time zone. A name that the node does not know
// fails the start with its own code before anything is pulled, and is never
// handed to a container.
//
// Task: TASK-0558 AC-03
func TestStartUsesTheServersTimezone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEggHarness(t, true)
		defer e.close()
		e.o.Egg.KnownZone = func(name string) bool { return name == "Asia/Tokyo" }
		e.restart(t)
		e.spec.Timezone = new("Mars/Base")
		create := command(e.spec.GetServerId(), "create")
		e.submit(t, create)
		synctest.Wait()
		want(t, e.result(t, create), "done", "") // the container that never runs
		pulls, launches := e.images.pulls, len(e.rt.launches)
		want(t, e.result(t, e.send(t, "start")), "done", codeZoneUnknown)
		if e.images.pulls != pulls || len(e.rt.launches) != launches {
			t.Fatalf("pulls %d → %d, creates %d → %d", pulls, e.images.pulls, launches, len(e.rt.launches))
		}
		for i, zone := range []string{"Asia/Tokyo", ""} {
			e.spec.Timezone, e.spec.Generation = new(zone), uint64(i)+2
			start := command(e.spec.GetServerId(), "start")
			start.GetStartServer().Generation = e.spec.GetGeneration()
			e.submit(t, start)
			synctest.Wait()
			want(t, e.result(t, start), "done", "")
			e.send(t, "stop")
			if got := e.rt.launches[len(e.rt.launches)-1].Timezone; got != zone {
				t.Errorf("zone %q: launched with %q", zone, got)
			}
		}
		for _, l := range e.rt.launches {
			if l.Timezone == "Mars/Base" {
				t.Error("an unknown zone reached a container")
			}
		}
	})
}
