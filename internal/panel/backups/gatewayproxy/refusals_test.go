package gatewayproxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestRefusalsPersistBefore507AndSurviveRestartAndMeasurement(t *testing.T) {
	p, id := newTestProxy(t, 1, 100, 100, nil)
	now := time.Date(2026, 11, 24, 12, 0, 0, 123, time.UTC)
	p.cfg.Now = func() time.Time { return now }
	if status := upload(p, id, 2); status != 507 {
		t.Fatal(status)
	}
	journal, err := ReadRefusals(p.cfg.StateFile)
	if err != nil || len(journal.Events) != 1 || journal.ID == "" || journal.Through != 1 || journal.Events[0].RepositoryID != id || !journal.Events[0].At.Equal(now) {
		t.Fatal("507 evidence was not durable")
	}
	restarted, err := New(p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	after, err := ReadRefusals(p.cfg.StateFile)
	if err != nil || after.ID != journal.ID || after.Through != journal.Through {
		t.Fatal("restart lost refusal identity")
	}
	b := p.budgets
	b.Revision++
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(p.cfg.BudgetsFile, data) != nil {
		t.Fatal("measurement")
	}
	if restarted.Reload() != nil {
		t.Fatal("reload")
	}
	after, err = ReadRefusals(p.cfg.StateFile)
	if err != nil || len(after.Events) != 1 {
		t.Fatal("measurement consumed unacknowledged evidence")
	}
	b.RefusalAckJournalID = journal.ID
	b.RefusalAckSequence = 1
	data, err = json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if writePanelFile(p.cfg.BudgetsFile, data) != nil {
		t.Fatal("acknowledgment")
	}
	if restarted.Reload() != nil {
		t.Fatal("ack reload")
	}
	after, err = ReadRefusals(p.cfg.StateFile)
	if err != nil || len(after.Events) != 0 || after.Through != 1 {
		t.Fatal("durable acknowledgment did not trim journal")
	}
}

func TestRefusalJournalFailureAndSaturationReturn503(t *testing.T) {
	for _, full := range []bool{false, true} {
		t.Run(strings.ToLower(map[bool]string{false: "write-failure", true: "full"}[full]), func(t *testing.T) {
			p, id := newTestProxy(t, 1, 100, 100, nil)
			if full {
				for i := range MaxRefusals {
					p.state.Refusals = append(p.state.Refusals, Refusal{Sequence: int64(i + 1), RepositoryID: id, At: time.Now()})
				}
				p.state.RefusalSequence = MaxRefusals
			} else {
				p.cfg.StateFile = p.cfg.BudgetsFile + "/not-a-directory"
			}
			if status := upload(p, id, 2); status != http.StatusServiceUnavailable {
				t.Fatalf("unrecorded refusal returned %d", status)
			}
		})
	}
}
