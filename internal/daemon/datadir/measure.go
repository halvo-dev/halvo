package datadir

import (
	"context"
	"time"

	"github.com/halvo/halvo/internal/daemon/quota"
)

// DiskState is the disk state of a server (§ 3, D68).
type DiskState int

// Disk states; the zero value is ok.
const (
	DiskOK DiskState = iota
	DiskWarning
	DiskExceeded
	DiskUnknown
)

// Result is one scan result relative to the limit.
type Result int

// Scan results of the § 3 table columns.
const (
	BelowWarning Result = iota // < 95 %
	Warning                    // ≥ 95 % and ≤ 100 %
	Over                       // > 100 %
	Unknown                    // the scan hit a limit or failed
)

// UnknownLimit is the count of consecutive unknown scans that acts like
// > 100 % (fail closed, D5).
const UnknownLimit = 3

// Classify maps a measured usage onto the table columns (D68: exactly 95 %
// is warning; measured mode stops above 100 %).
func Classify(used, limit int64, err error) Result {
	switch {
	case err != nil || limit <= 0:
		return Unknown
	case used > limit:
		return Over
	case used*100 >= limit*95:
		return Warning
	}
	return BelowWarning
}

// Transition is the § 3 table: the next state, the next unknown count and
// whether the server must be stopped now (exit reason disk_quota_exceeded).
func Transition(state DiskState, unknown int, r Result) (DiskState, int, bool) {
	switch r {
	case BelowWarning:
		return DiskOK, 0, false
	case Warning:
		return DiskWarning, 0, false
	case Over:
		return DiskExceeded, 0, state != DiskExceeded
	}
	if state == DiskExceeded {
		return DiskExceeded, unknown, false
	}
	unknown++
	if unknown >= UnknownLimit {
		return DiskExceeded, 0, true
	}
	return state, unknown, false
}

type measurement struct {
	state   DiskState
	unknown int
	used    int64
	known   bool
	at      time.Time
}

// Observe applies one scan of id (limit in force) to the table and reports
// whether the server must be stopped. Unlimited servers are scanned for the
// display only and never stopped (D40).
func (m *Manager) Observe(id string, limit int64, used int64, err error, at time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.measured[id]
	if s == nil {
		s = &measurement{}
		m.measured[id] = s
	}
	if err == nil {
		s.used, s.known, s.at = used, true, at
	}
	if limit == Unlimited {
		s.state = DiskOK
		if err != nil {
			s.state = DiskUnknown
		}
		return false
	}
	next, unknown, stop := Transition(s.state, s.unknown, Classify(used, limit, err))
	s.state, s.unknown = next, unknown
	return stop
}

// StartAllowed is the start check of § 3 and § 2: a measured exceeded state
// refuses with quota_exceeded, an unlimited server while the reserve
// monitor is tripped with disk_reserve_exceeded.
func (m *Manager) StartAllowed(id string, limit int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit == Unlimited {
		if m.tripped[m.cfg.ServersDir] {
			return ErrReserveExceeded
		}
		return nil
	}
	if s := m.measured[id]; s != nil && s.state == DiskExceeded {
		return ErrQuotaExceeded
	}
	return nil
}

// Measured reports whether id needs scans: every server in measured and
// project_quota_without_userns modes (D5), and unlimited servers for display.
func (m *Manager) Measured() bool {
	return m.cfg.Quota.Mode() != quota.ModeProjectQuota
}

// LatchEDQUOT records an EDQUOT seen by a daemon write (D78).
func (m *Manager) LatchEDQUOT(id string) {
	m.mu.Lock()
	m.edquot[id] = true
	m.mu.Unlock()
}

// Disk is the disk part of a resource report.
type Disk struct {
	State      DiskState
	Used       int64
	Known      bool
	Quota      int64 // the limit in force (−1 = unlimited)
	FromQuota  bool  // source quota (else scan)
	MeasuredAt time.Time
}

// slack is the hard-mode slack of D78 for id's data filesystem
// (quotaSlack: one block, or the XFS delalloc reservation).
func (m *Manager) slack(id string, limit int64) int64 {
	geometry := m.cfg.Geometry
	if geometry == nil {
		geometry = fsGeometry
	}
	magic, bsize := geometry(m.cfg.Quota.Dir(id))
	folio := m.cfg.Folio
	if folio == nil {
		folio = maxFolio
	}
	return quotaSlack(magic, bsize, limit, folio())
}

// Disk returns the disk figures of id: in hard modes sampled from quotactl
// (≥ quota − the filesystem's slack, or a latched EDQUOT → exceeded until
// < 95 %, D68, D78, D86), else the last scan.
func (m *Manager) Disk(ctx context.Context, id string) Disk {
	limit := m.Applied(id)
	d := Disk{Quota: limit, State: DiskUnknown}
	if m.Hard() {
		used, _, err := m.cfg.Quota.Usage(ctx, id)
		if err != nil {
			return d
		}
		d.Used, d.Known, d.FromQuota, d.MeasuredAt = used, true, true, time.Now().UTC()
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case limit == Unlimited:
			d.State = DiskOK
		case used*100 < limit*95:
			d.State = DiskOK
			delete(m.edquot, id)
		case m.edquot[id] || used >= limit-m.slack(id, limit):
			d.State = DiskExceeded
		default:
			d.State = DiskWarning
		}
		return d
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.measured[id]
	if s == nil || !s.known {
		return d
	}
	d.Used, d.Known, d.MeasuredAt, d.State = s.used, true, s.at, s.state
	if s.unknown > 0 && s.state != DiskExceeded {
		d.State = DiskUnknown
	}
	return d
}

// CheckReserve is the reserve monitor (§ 2, every 10 s): it reports whether
// the data filesystem's free space is below --disk-reserve and records the
// state for StartAllowed. The caller stops every running unlimited-disk
// server when it returns true.
func (m *Manager) CheckReserve() (bool, error) {
	_, free, err := m.cfg.Statfs(m.cfg.ServersDir)
	if err != nil {
		return false, err
	}
	tripped := free < m.cfg.Reserve
	m.mu.Lock()
	m.tripped[m.cfg.ServersDir] = tripped
	m.mu.Unlock()
	return tripped, nil
}

// ReserveTripped reports the last reserve monitor state.
func (m *Manager) ReserveTripped() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tripped[m.cfg.ServersDir]
}

// Unlimited lists the tracked unlimited-disk servers.
func (m *Manager) Unlimited() []string {
	var out []string
	for id, limit := range m.snapshot() {
		if limit == Unlimited {
			out = append(out, id)
		}
	}
	return out
}

// MeasureOnce scans id once (§ 3) and reports whether it must be stopped.
func (m *Manager) MeasureOnce(ctx context.Context, id string) bool {
	scan := m.scanner()
	limit := m.Applied(id)
	if scan == nil || limit == 0 {
		return false
	}
	used, err := scan(ctx, id)
	return m.Observe(id, limit, used, err, time.Now().UTC())
}
