package backups

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/backups/gatewayctl"
	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0012 D55 (TASK-0157 F3): the panel and the proxy never run systemctl;
// they queue requests for the root helper and wait for its answer.
func TestGatewayUnitsGoThroughTheHelperSpool(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spool, temp, results := filepath.Join(base, "spool"), filepath.Join(base, "tmp"), filepath.Join(base, "results")
	for _, d := range []string{spool, temp, results} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	var seen []gatewayctl.Request
	answer := "ok"
	// The fake helper answers every queued request.
	old := gatewayUnits
	t.Cleanup(func() { gatewayUnits = old })
	gatewayUnits = gatewayctl.Client{Spool: spool, Temp: temp, Results: results, Timeout: time.Minute,
		Wait: func(context.Context, time.Duration) error {
			entries, err := os.ReadDir(spool)
			if err != nil {
				return err
			}
			for _, e := range entries {
				data, err := os.ReadFile(filepath.Join(spool, e.Name())) //nolint:gosec // the test's spool
				if err != nil {
					return err
				}
				var r gatewayctl.Request
				if err := json.Unmarshal(data, &r); err != nil {
					return err
				}
				seen = append(seen, r)
				_ = os.Remove(filepath.Join(spool, e.Name()))
				name := e.Name()[:len(e.Name())-len(".json")]
				if err := os.WriteFile(filepath.Join(results, name), []byte(answer+"\n"), 0o644); err != nil { //nolint:gosec // test result
					return err
				}
			}
			return nil
		}}
	target := ids.New(ids.BackupTarget)
	if err := systemReload(t.Context(), target, false); err != nil {
		t.Fatal(err)
	}
	if err := systemReload(t.Context(), target, true); err != nil {
		t.Fatal(err)
	}
	if err := RestartGateway(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	want := []gatewayctl.Request{
		{TargetID: target, Unit: gatewayctl.UnitUpstream, Verb: gatewayctl.VerbReload}, {TargetID: target, Unit: gatewayctl.UnitProxy, Verb: gatewayctl.VerbReload},
		{TargetID: target, Unit: gatewayctl.UnitUpstream, Verb: gatewayctl.VerbRestart}, {TargetID: target, Unit: gatewayctl.UnitProxy, Verb: gatewayctl.VerbReload},
		{TargetID: target, Unit: gatewayctl.UnitUpstream, Verb: gatewayctl.VerbRestart},
	}
	if !slices.Equal(seen, want) {
		t.Fatalf("requests\n got %v\nwant %v", seen, want)
	}
	// A refusal or a bad ID fails without a unit operation.
	answer = "refused"
	if systemReload(t.Context(), target, false) == nil || RestartGateway(t.Context(), target) == nil {
		t.Fatal("a refused request succeeded")
	}
	n := len(seen)
	if systemReload(t.Context(), "bkt_../x", false) == nil || RestartGateway(t.Context(), "nope") == nil || len(seen) != n {
		t.Fatal("an invalid target was queued")
	}
}
