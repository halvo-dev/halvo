package http

import (
	"net/url"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/clock"
)

// Task: TASK-0451 AC-02
// Task: TASK-0451 AC-03
// Task: TASK-0459 AC-02
func TestNodeJSONOutageWindow(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.FixedZone("test", 3600))
	panelStart := now.Add(-2 * time.Minute)
	clk := clock.NewManual(panelStart.Add(500 * time.Nanosecond))
	svc, err := infra.NewService(nil, clk, nil, infra.Config{PanelURL: &url.URL{Scheme: "https", Host: "panel.example"}})
	if err != nil {
		t.Fatal(err)
	}
	beforeStart := panelStart.Add(-time.Microsecond)
	atThreshold := now.Add(-infra.OnlineWindow)
	seen, start, end := now.Add(-time.Minute), now.Add(-time.Hour), now.Add(-30*time.Minute)
	version := infra.ContractVersion
	for _, tt := range []struct {
		name       string
		epoch      int64
		seen       *time.Time
		hasHistory bool
		wantStart  *time.Time
		wantEnd    *time.Time
	}{
		{"pending", 0, nil, true, nil, nil},
		{"never connected", 1, nil, true, nil, nil},
		{"before startup", 1, &beforeStart, false, nil, nil},
		{"before startup with history", 1, &beforeStart, true, &start, &end},
		{"at startup", 1, &panelStart, false, &panelStart, nil},
		{"ongoing", 1, &seen, true, &seen, nil},
		{"exact offline threshold", 1, &atThreshold, true, &atThreshold, nil},
		{"completed", 1, &now, true, &start, &end},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var storedStart, storedEnd *time.Time
			if tt.hasHistory {
				storedStart, storedEnd = &start, &end
			}
			n := infra.Node{Epoch: tt.epoch, LastSeenAt: tt.seen, ContractVersion: &version, LastOutageStartedAt: storedStart, LastOutageEndedAt: storedEnd}
			out := nodeJSON(n, now, svc.StartedAt())
			for _, pair := range [][2]*time.Time{{out.LastOutageStartedAt, tt.wantStart}, {out.LastOutageEndedAt, tt.wantEnd}} {
				got, want := pair[0], pair[1]
				if want == nil {
					if got != nil {
						t.Fatalf("got %v, want nil", got)
					}
				} else if got == nil || !got.Equal(*want) || got.Location() != time.UTC {
					t.Fatalf("got %v, want %v in UTC", got, want)
				}
			}
			if n.LastOutageStartedAt != storedStart || n.LastOutageEndedAt != storedEnd {
				t.Fatal("read modified stored window")
			}
		})
	}
}
