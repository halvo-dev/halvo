package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/riverqueue/river"

	"github.com/halvo/halvo/gen/permissions"
)

// System are the panel states behind the system banners (D14, D30(4)) and
// the system-state notifications (D30(3)); the composition root wires
// them from the owning modules. A nil function contributes nothing.
type System struct {
	// Updates is the SPEC-0012 update state (maintenance, the open panel
	// run, release keys, the index and the available version).
	Updates func(ctx context.Context) (UpdateState, error)
	// MailPaused reports the SPEC-0008 D63 status: session-level SMTP
	// failures pause delivery (SPEC-0012 D45(10)).
	MailPaused func(ctx context.Context) (bool, error)
	// RecoveryMissing reports that no recovery public key exists
	// (SPEC-0006 D9, SPEC-0012 D33).
	RecoveryMissing func(ctx context.Context) (bool, error)
	// Nodes are the enrolled nodes with their offline and outdated state.
	Nodes func(ctx context.Context) ([]NodeState, error)
}

// UpdateState is the SPEC-0012 state behind maintenance,
// update_in_progress, release_keys_missing, update_index_expired and
// update_available.
type UpdateState struct {
	Maintenance        bool   // the D13 maintenance marker
	OpenRun            string // the requested or running panel run, "" for none
	ReleaseKeysMissing bool   // D48: no release key is shipped
	IndexExpired       bool   // D48: the stored channel index expired
	// IndexExpiredSince is when the index expired: the occurrence a
	// dismissal of update_index_expired is bound to (review F3).
	IndexExpiredSince time.Time
	Available         string // the newest release newer than the installed one, "" for none
}

// NodeState is one enrolled node for the system-state notifications.
type NodeState struct {
	ID       string
	Name     string
	Offline  bool
	LastSeen *time.Time
	Outdated bool
	Version  string
	// Advisories are the runtime advisory IDs the node matches (SPEC-0012
	// D54), in list order; empty when none.
	Advisories []string
}

// Evaluate produces the system-state notifications by direct calls (D13,
// D30(3)): update_available once per version for admins with
// admin.updates.read; node_offline once per outage and node_outdated once
// per daemon version for admins with admin.nodes.read on that node;
// node_runtime_vulnerable once per node and matched advisory set for the
// same admins (SPEC-0012 D54);
// recovery_words_missing once for admins with admin.backups.manage while
// no recovery public key exists. Each is idempotent per recipient by its
// dedupe key, so a rerun adds nothing.
func (s *Service) Evaluate(ctx context.Context) error {
	sys := s.System
	var errs []error
	notify := func(in Input, p permissions.Permission, node string) {
		users, err := s.AdminRecipients(ctx, s.Pool, p, node)
		if err == nil && len(users) > 0 {
			err = s.Insert(ctx, in, users)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if sys.Updates != nil {
		st, err := sys.Updates(ctx)
		switch {
		case err != nil:
			errs = append(errs, err)
		case st.Available != "":
			v := st.Available
			notify(Input{Kind: UpdateAvailable, Params: map[string]string{"version": v}, Link: "/admin/updates",
				DedupeKey: "update_available:" + v}, permissions.AdminUpdatesRead, "")
		}
	}
	if sys.Nodes != nil {
		nodes, err := sys.Nodes(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		for _, n := range nodes {
			link := "/admin/nodes/" + n.ID
			if n.Offline {
				since := "never"
				if n.LastSeen != nil {
					since = strconv.FormatInt(n.LastSeen.UnixMicro(), 10)
				}
				notify(Input{Kind: NodeOffline, Params: map[string]string{"node_name": n.Name}, Link: link, NodeID: n.ID,
					DedupeKey: "node_offline:" + n.ID + ":" + since}, permissions.AdminNodesRead, n.ID)
			}
			if n.Outdated {
				notify(Input{Kind: NodeOutdated, Params: map[string]string{"node_name": n.Name, "version": n.Version}, Link: link, NodeID: n.ID,
					DedupeKey: "node_outdated:" + n.ID + ":" + n.Version}, permissions.AdminNodesRead, n.ID)
			}
			// SPEC-0012 D54 (S-14): once per node and matched advisory set, so
			// a newly listed advisory notifies again.
			if len(n.Advisories) > 0 {
				notify(Input{Kind: NodeRuntimeVulnerable, Params: map[string]string{"node_name": n.Name, "advisories": strings.Join(n.Advisories, ", ")},
					Link: link, NodeID: n.ID, DedupeKey: advisoryDedupeKey(n.ID, n.Advisories)}, permissions.AdminNodesRead, n.ID)
			}
		}
	}
	if sys.RecoveryMissing != nil {
		missing, err := sys.RecoveryMissing(ctx)
		switch {
		case err != nil:
			errs = append(errs, err)
		case missing:
			notify(Input{Kind: RecoveryWordsMissing, Params: map[string]string{}, Link: "/admin/backups/recovery",
				DedupeKey: "recovery_words_missing"}, permissions.AdminBackupsManage, "")
		}
	}
	errs = append(errs, s.clearStaleDismissals(ctx))
	return errors.Join(errs...)
}

// advisoryDedupeKey binds a node_runtime_vulnerable notification to the
// node and its sorted advisory set (bounded: a hash, not the IDs).
func advisoryDedupeKey(nodeID string, ids []string) string {
	sorted := slices.Sorted(slices.Values(ids))
	sum := sha256.Sum256([]byte(strings.Join(sorted, ",")))
	return "node_runtime_vulnerable:" + nodeID + ":" + hex.EncodeToString(sum[:16])
}

// EvaluateArgs is the periodic system-state job.
type EvaluateArgs struct{}

// Kind implements river.JobArgs.
func (EvaluateArgs) Kind() string { return "notifications.evaluate" }

type evaluateWorker struct {
	river.WorkerDefaults[EvaluateArgs]
	s *Service
}

func (w *evaluateWorker) Work(ctx context.Context, _ *river.Job[EvaluateArgs]) error {
	return w.s.Evaluate(ctx)
}

// EvaluateInterval is the cadence of the system-state evaluation.
const EvaluateInterval = 5 * time.Minute

// Register adds the notification workers.
func Register(workers *river.Workers, s *Service) {
	river.AddWorker(workers, &evaluateWorker{s: s})
}

// Periodic returns the notification jobs. The 90-day retention runs with
// the daily activity maintenance (a Pruner, P-BASE-09).
func Periodic() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(EvaluateInterval), func() (river.JobArgs, *river.InsertOpts) {
			return EvaluateArgs{}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}),
	}
}
