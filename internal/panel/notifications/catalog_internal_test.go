package notifications

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

// TASK-0124 (SPEC-0013 D18, D30(3)): the params tables cover every kind,
// InsertTx refuses a param its kind does not list, and a system banner
// keeps only its listed params, so tools/i18ncheck's placeholder check
// sees what the producers write.
func TestParamTables(t *testing.T) {
	if got := slices.Sorted(maps.Keys(KindParams)); !slices.Equal(got, slices.Sorted(slices.Values(Kinds))) {
		t.Fatalf("KindParams kinds %v != Kinds %v", got, Kinds)
	}
	if got, want := slices.Sorted(maps.Keys(SystemBannerParams)), slices.Sorted(maps.Keys(systemSeverity)); !slices.Equal(got, want) {
		t.Fatalf("SystemBannerParams kinds %v != %v", got, want)
	}
	err := (&Service{}).InsertTx(context.Background(), nil, Input{Kind: BackupFailed, Params: map[string]string{"serverName": "x"}}, []string{"usr_1"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("unlisted param: %v", err)
	}
	b := systemBanner(SystemNodeGuardFailed, "nod_1", map[string]string{"node_name": "n1", "node_count": "2", "extra": "x"}, "", time.Now())
	if !maps.Equal(b.Params, map[string]string{"node_name": "n1", "node_count": "2"}) {
		t.Fatalf("banner params %v", b.Params)
	}
	if b := systemBanner(SystemMaintenance, "", map[string]string{"node_name": "n1"}, "", time.Now()); len(b.Params) != 0 {
		t.Fatalf("maintenance params %v", b.Params)
	}
}
