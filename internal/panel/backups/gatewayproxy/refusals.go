package gatewayproxy

import (
	"errors"
	"math"
	"os"
	"time"

	"github.com/halvo/halvo/internal/shared/ids"
)

// MaxRefusals bounds the unacknowledged journal. Saturation or a failed durable
// write returns 503, never an unrecorded 507. The panel drains it every minute.
const MaxRefusals = 4096

// Refusal is the durable evidence for one HTTP 507, without credentials or paths.
type Refusal struct {
	Sequence     int64     `json:"sequence"`
	RepositoryID string    `json:"repository_id"`
	At           time.Time `json:"at"`
}

// RefusalJournal survives proxy restarts; a new ID distinguishes a replaced
// state file. Acknowledgment only removes events already persisted by the panel.
type RefusalJournal struct {
	ID      string
	Through int64
	Events  []Refusal
}

func validRefusals(s counters) bool {
	if s.RefusalSequence > 0 && s.RefusalJournalID == "" {
		return false
	}
	if s.RefusalSequence < 0 || len(s.Refusals) > MaxRefusals {
		return false
	}
	if s.RefusalJournalID != "" && !ids.Valid(ids.Command, s.RefusalJournalID) {
		return false
	}
	var previous int64
	for _, event := range s.Refusals {
		if s.RefusalJournalID == "" || event.Sequence <= previous || event.Sequence > s.RefusalSequence || !ids.Valid(ids.BackupRepository, event.RepositoryID) || !validRefusalTime(event.At) {
			return false
		}
		previous = event.Sequence
	}
	return true
}
func validRefusalTime(at time.Time) bool { return at.Year() >= 1970 && at.Year() <= 2261 }

// ReadRefusals reads only the bounded local state file; it performs no network I/O.
func ReadRefusals(path string) (RefusalJournal, error) {
	s, err := readJSON[counters](path)
	if errors.Is(err, os.ErrNotExist) {
		return RefusalJournal{}, nil
	}
	if err != nil {
		return RefusalJournal{}, err
	}
	if !validRefusals(s) {
		return RefusalJournal{}, errors.New("gatewayproxy: invalid refusal journal")
	}
	return RefusalJournal{ID: s.RefusalJournalID, Through: s.RefusalSequence, Events: s.Refusals}, nil
}

// recordRefusal runs under admission's mutex and persists before returning 507.
func (p *Proxy) recordRefusal(repository string) error {
	if len(p.state.Refusals) >= MaxRefusals || p.state.RefusalSequence == math.MaxInt64 {
		return errors.New("gatewayproxy: refusal journal full")
	}
	now := time.Now()
	if p.cfg.Now != nil {
		now = p.cfg.Now()
	}
	now = now.UTC()
	if !validRefusalTime(now) {
		return errors.New("gatewayproxy: invalid refusal time")
	}
	p.state.RefusalSequence++
	p.state.Refusals = append(p.state.Refusals, Refusal{Sequence: p.state.RefusalSequence, RepositoryID: repository, At: now})
	if err := p.persist(); err != nil {
		p.failed = true
		return err
	}
	return nil
}
func (p *Proxy) ackRefusals(b Budgets) error {
	if b.RefusalAckJournalID == "" || b.RefusalAckJournalID != p.state.RefusalJournalID {
		return nil
	}
	if b.RefusalAckSequence > p.state.RefusalSequence {
		return errors.New("gatewayproxy: invalid refusal acknowledgment")
	}
	kept := p.state.Refusals[:0]
	for _, event := range p.state.Refusals {
		if event.Sequence > b.RefusalAckSequence {
			kept = append(kept, event)
		}
	}
	p.state.Refusals = kept
	return nil
}
