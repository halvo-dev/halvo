package store

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// Hello repeats the latest installation of each server for 7 days, like the
// latest update. An older one is left out as soon as the next has arrived, also
// while that one runs.
//
// Task: TASK-0720 AC-01, AC-02
func TestLatestInstallationStaysInHello(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openTest(t, t.TempDir(), 1)
		defer func() { _ = s.Close() }()
		add := func(id, server, action, phase string) {
			t.Helper()
			c := &Command{ID: id, ServerID: server, Action: action, Phase: phase}
			if phase == "done" {
				c.CompletedAt = time.Now()
			}
			if err := s.Commit(t.Context(), nil, []*Command{c}, nil); err != nil {
				t.Fatal(err)
			}
		}
		want := func(when string, want ...string) {
			t.Helper()
			_, commands, _, err := s.Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, c := range commands {
				got = append(got, c.ID)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", when, got, want)
			}
		}
		add("first", "a", "install", "done")
		synctest.Sleep(time.Minute)
		add("other", "b", "install", "done")
		add("second", "a", "install", "done")
		add("start", "a", "start", "done")
		add("update", "a", "update", "done")
		want("within the hour", "first", "other", "second", "start", "update")
		synctest.Sleep(2 * time.Hour)
		want("after two hours", "other", "second", "update")
		add("third", "a", "install", "accepted")
		want("while the next runs", "other", "third", "update")
		add("third", "a", "install", "done")
		synctest.Sleep(7*24*time.Hour - time.Hour)
		want("after almost 7 days", "third")
		synctest.Sleep(2 * time.Hour)
		want("after 7 days")
	})
}
