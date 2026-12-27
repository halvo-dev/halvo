package servers

import (
	"context"
	"encoding/json"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// ResourceHistoryRetention is the fixed observation window (SPEC-0004 D90).
const ResourceHistoryRetention = 24 * time.Hour

// ResourceHistoryPoint contains one observed UTC minute, never a filled gap.
type ResourceHistoryPoint struct {
	T           time.Time `json:"t"`
	CPUPercent  float64   `json:"cpu_percent"`
	MemoryBytes int64     `json:"memory_bytes"`
	DiskBytes   *int64    `json:"disk_bytes"`
	RxBytesPerS float64   `json:"rx_bytes_per_s"`
	TxBytesPerS float64   `json:"tx_bytes_per_s"`
}

// ResourceHistoryLimits are the desired limits; nil denotes unlimited.
type ResourceHistoryLimits struct {
	CPUPercent  *int32 `json:"cpu_percent"`
	MemoryBytes *int64 `json:"memory_bytes"`
	DiskBytes   *int64 `json:"disk_bytes"`
}

// ResourceHistory is a bounded, minute-aligned window [From, To).
type ResourceHistory struct {
	IntervalSeconds int                    `json:"interval_seconds"`
	From            time.Time              `json:"from"`
	To              time.Time              `json:"to"`
	Points          []ResourceHistoryPoint `json:"points"`
	Limits          ResourceHistoryLimits  `json:"limits"`
}

func historyRange(window string) (time.Duration, error) {
	switch window {
	case "1h":
		return time.Hour, nil
	case "6h":
		return 6 * time.Hour, nil
	case "24h":
		return ResourceHistoryRetention, nil
	default:
		return 0, problem.Validation(problem.Field("/range", apierrors.ValidationFailed))
	}
}

func counterRate(current, previous *uint64, elapsed time.Duration) float64 {
	// Do not average across an outage or invent a spike at a restart.
	if current == nil || previous == nil || elapsed <= 0 || elapsed > 90*time.Second || *current < *previous {
		return 0
	}
	return float64(*current-*previous) / elapsed.Seconds()
}

// writeResourceHistory adds the samples of one report to the minute of
// sampled, for the servers in stored; previous holds their last samples.
func writeResourceHistory(ctx context.Context, q *store.Queries, sampled time.Time, stored []string, samples, previous map[string]SampleJSON) error {
	if len(stored) == 0 {
		return nil
	}
	rows := store.UpsertResourceHistoryParams{Minute: sampled.UTC().Truncate(time.Minute)}
	for _, id := range stored {
		current, before := samples[id], previous[id]
		// Validation bounds these at ingestion; keep this helper safe for callers
		// of ApplyReportServers as well as the validated NodeLink entry point.
		if current.MemoryBytes > 1<<63-1 {
			return ErrInvalidMessage
		}
		disk := int64(-1) // unknown
		if current.DiskUsedBytes != nil {
			used := *current.DiskUsedBytes
			if used > 1<<63-1 {
				return ErrInvalidMessage
			}
			disk = int64(used)
		}
		elapsed := current.SampledAt.Sub(before.SampledAt)
		rows.Ids = append(rows.Ids, id)
		rows.CpuPercent = append(rows.CpuPercent, current.CPUUsagePercent)
		rows.MemoryBytes = append(rows.MemoryBytes, int64(current.MemoryBytes))
		rows.DiskBytes = append(rows.DiskBytes, disk)
		rows.RxBytesPerS = append(rows.RxBytesPerS, counterRate(current.NetworkRxBytes, before.NetworkRxBytes, elapsed))
		rows.TxBytesPerS = append(rows.TxBytesPerS, counterRate(current.NetworkTxBytes, before.NetworkTxBytes, elapsed))
	}
	return dbErr2("upsert resource history", q.UpsertResourceHistory(ctx, rows))
}

// History checks client console visibility or application node scope before
// reading the server's resource observations. Validation follows authorization.
func (s *Service) History(ctx context.Context, subj authz.Subject, id, window string, application bool) (ResourceHistory, error) {
	var srv Server
	var err error
	if application {
		if err = s.adminServerCheck(ctx, subj, permissions.AdminServersRead, id); err != nil {
			return ResourceHistory{}, err
		}
		srv, err = s.load(ctx, s.Pool, id)
		if err == nil && srv.DeletionState != nil && *srv.DeletionState == DeletionForced {
			return ResourceHistory{}, errNotFound
		}
		if err == nil {
			err = s.adminNodeCheck(ctx, subj, permissions.AdminServersRead, srv.NodeID)
		}
	} else {
		srv, err = s.visible(ctx, subj, id)
		if err == nil {
			err = denied(s.Authz.Check(ctx, subj, permissions.ServerConsoleRead, srv.resource()))
		}
	}
	if err != nil {
		return ResourceHistory{}, err
	}
	duration, err := historyRange(window)
	if err != nil {
		return ResourceHistory{}, err
	}
	to := s.Clock.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	out := ResourceHistory{IntervalSeconds: 60, From: to.Add(-duration), To: to, Points: []ResourceHistoryPoint{}}
	memory := int64(srv.Limits.MemoryMiB) << 20
	out.Limits.MemoryBytes = &memory
	if !srv.Limits.UnlimitedCPU {
		out.Limits.CPUPercent = &srv.Limits.CPUPercent
	}
	if !srv.Limits.UnlimitedDisk {
		disk := int64(srv.Limits.DiskMiB) << 20
		out.Limits.DiskBytes = &disk
	}
	rows, err := store.New(s.Pool).ResourceHistory(ctx, store.ResourceHistoryParams{ServerID: id, FromMinute: out.From, ToMinute: out.To})
	if err != nil {
		return ResourceHistory{}, dbErr("read resource history", err)
	}
	for _, row := range rows {
		out.Points = append(out.Points, ResourceHistoryPoint{T: row.Minute.UTC(), CPUPercent: row.CpuPercent,
			MemoryBytes: row.MemoryBytes, DiskBytes: row.DiskBytes, RxBytesPerS: row.RxBytesPerS, TxBytesPerS: row.TxBytesPerS})
	}
	return out, nil
}

// CurrentResources returns the latest observation, independent of node liveness.
func (s *Service) CurrentResources(ctx context.Context, subj authz.Subject, serverID string) (SampleJSON, error) {
	srv, err := s.operable(ctx, subj, serverID)
	if err != nil {
		return SampleJSON{}, err
	}
	if err := s.require(ctx, subj, srv, permissions.ServerConsoleRead); err != nil {
		return SampleJSON{}, err
	}
	rows, err := store.New(s.Pool).Samples(ctx, []string{srv.ID})
	if err != nil {
		return SampleJSON{}, dbErr("read latest resource sample", err)
	}
	if len(rows) == 0 {
		return SampleJSON{}, errNotFound
	}
	var sample SampleJSON
	if err := json.Unmarshal(rows[0].Sample, &sample); err != nil {
		return SampleJSON{}, dbErr("decode latest resource sample", err)
	}
	// History uses these internal counters to derive network rates.
	sample.NetworkRxBytes, sample.NetworkTxBytes = nil, nil
	return sample, nil
}

// PruneResourceHistory removes expired observations in independent batches of
// at most 10,000 rows, so a large backlog never holds one large transaction.
func (s *Service) PruneResourceHistory(ctx context.Context) error {
	cutoff := s.Clock.Now().UTC().Add(-ResourceHistoryRetention)
	for {
		n, err := store.New(s.Pool).PruneResourceHistory(ctx, cutoff)
		if err != nil {
			return dbErr("prune resource history", err)
		}
		if n < 10000 {
			return nil
		}
	}
}
