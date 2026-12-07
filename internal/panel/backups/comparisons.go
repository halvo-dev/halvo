package backups

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/infra/nodemaint"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/release"
)

// The coordinator assigned the W3 release floor; unknown development builds
// discover support through the daemon's unsupported-command result instead.
const compareBackupMinDaemonVersion = "0.92.0"

func supportsComparison(version string) bool {
	v, err := release.ParseVersion(version)
	if err != nil {
		return true
	}
	floor, _ := release.ParseVersion(compareBackupMinDaemonVersion)
	return v.Compare(floor) >= 0
}

const comparisonSelect = `SELECT c.id,c.backup_id,c.state,c.error_code,c.created_at,c.finished_at,c.result FROM backups.comparisons c JOIN backups.backups b ON b.id=c.backup_id `

func scanComparison(row pgx.Row) (openapi.BackupComparison, error) {
	var out openapi.BackupComparison
	var code *string
	var result []byte
	err := row.Scan(&out.Id, &out.BackupId, &out.State, &code, &out.CreatedAt, &out.FinishedAt, &result)
	if err != nil {
		return out, domainError(err)
	}
	if code != nil {
		urn := problem.TypeURI(*code)
		out.ErrorType = &urn
	}
	if result != nil {
		err = json.Unmarshal(result, &out.Result)
	}
	return out, err
}

// Comparison reads only the server-bound latest result within its short lifetime.
func (s *Service) Comparison(ctx context.Context, sub authz.Subject, server, backup string) (openapi.BackupComparison, error) {
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsRestore); err != nil {
		return openapi.BackupComparison{}, err
	}
	out, err := scanComparison(s.Pool.QueryRow(ctx, comparisonSelect+`WHERE c.server_id=$1 AND c.backup_id=$2 AND b.server_id=$1 AND b.deleted_at IS NULL AND c.created_at>$3 ORDER BY c.created_at DESC,c.id DESC LIMIT 1`, server, backup, s.Clock.Now().Add(-15*time.Minute)))
	return out, err
}

func comparisonUnavailable() error {
	return problem.New(apierrors.FeatureUnavailable, "The node does not support backup comparisons yet.")
}

// CreateComparison serializes the per-server rate bucket and all admissions
// with backup/restore/transfer mutations. No server runtime lock is taken.
func (s *Service) CreateComparison(ctx context.Context, sub authz.Subject, server, backup string) (openapi.BackupComparison, error) {
	var out openapi.BackupComparison
	if err := s.CheckClient(ctx, sub, server, permissions.ServerBackupsRestore); err != nil {
		return out, err
	}
	err := db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		v, err := s.lockServer(ctx, tx, server)
		if err != nil {
			return err
		}
		if err := s.clientCheck(ctx, tx, sub, v, permissions.ServerBackupsRestore); err != nil {
			return err
		}
		if err := nodemaint.Check(ctx, tx, server); err != nil {
			return err
		}
		// The comparison contract represents a moving repository as busy.
		if v.migrating {
			return busy()
		}
		if err := operationGate(v); err != nil {
			return err
		}
		var version, contract *string
		var seen *time.Time
		var connection int64
		if err := tx.QueryRow(ctx, `SELECT daemon_version,last_seen_at,hello_session,contract_version FROM infra.nodes WHERE id=$1`, v.node).Scan(&version, &seen, &connection, &contract); err != nil {
			return err
		}
		if seen == nil || !seen.After(s.Clock.Now().Add(-infra.OnlineWindow)) {
			return problem.New(apierrors.NodeOffline, "The node is offline.")
		}
		// ForContract cannot express CompareBackup to a previous-minor node.
		if contract == nil || *contract != infra.ContractVersion {
			return comparisonUnavailable()
		}
		if version != nil && !supportsComparison(*version) {
			return comparisonUnavailable()
		}
		var unsupported bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups.comparisons WHERE node_id=$1 AND daemon_version IS NOT DISTINCT FROM $2 AND hello_session=$3 AND error_code='feature_unavailable')`, v.node, version, connection).Scan(&unsupported); err != nil {
			return err
		}
		if unsupported {
			return comparisonUnavailable()
		}
		var repo, node string
		var snapshot, deletion *string
		var state string
		var deleting bool
		if err := tx.QueryRow(ctx, `SELECT b.repository_id,r.node_id,b.snapshot_id,b.state,b.deletion_state,r.delete_requested FROM backups.backups b JOIN backups.repositories r ON r.id=b.repository_id WHERE b.id=$1 AND b.server_id=$2 AND b.deleted_at IS NULL FOR UPDATE OF r,b`, backup, server).Scan(&repo, &node, &snapshot, &state, &deletion, &deleting); err != nil {
			return domainError(err)
		}
		if node != v.node {
			return problem.New(apierrors.BackupWrongNode, "The backup belongs to another node.")
		}
		if state != "succeeded" || snapshot == nil || deletion != nil {
			return problem.New(apierrors.BackupNotReady, "The backup is not ready.")
		}
		if deleting {
			return busy()
		}
		if err := s.checkSharedAdmissionTx(ctx, tx, repo); err != nil {
			return err
		}
		// Silence never releases a repository lease. A bounded comparison may
		// nevertheless end failed once its command window has expired.
		if _, err := tx.Exec(ctx, `UPDATE backups.comparisons c SET state='failed',error_code='command_expired',finished_at=$2 WHERE c.server_id=$1 AND c.state='pending' AND EXISTS(SELECT 1 FROM backups.operation_commands o WHERE o.operation='compare' AND o.operation_id=c.id AND o.expires_at<=$2)`, server, s.Clock.Now()); err != nil {
			return err
		}
		var pendingBackup, pendingID string
		err = tx.QueryRow(ctx, `SELECT id,backup_id FROM backups.comparisons WHERE server_id=$1 AND state='pending'`, server).Scan(&pendingID, &pendingBackup)
		if err == nil {
			if pendingBackup != backup {
				return problem.RateLimited(time.Minute)
			}
			out, err = scanComparison(tx.QueryRow(ctx, comparisonSelect+`WHERE c.id=$1`, pendingID))
			return err
		}
		if !db.IsNoRows(err) {
			return err
		}
		var count int
		var oldest *time.Time
		if err := tx.QueryRow(ctx, `SELECT count(*),min(created_at) FROM backups.comparisons WHERE server_id=$1 AND created_at>$2`, server, s.Clock.Now().Add(-time.Hour)).Scan(&count, &oldest); err != nil {
			return err
		}
		if count >= 10 && oldest != nil {
			return problem.RateLimited(oldest.Add(time.Hour).Sub(s.Clock.Now()))
		}
		id, now := ids.New(ids.BackupComparison), s.Clock.Now()
		if _, err := tx.Exec(ctx, `INSERT INTO backups.comparisons(id,server_id,backup_id,created_at,node_id,daemon_version,hello_session) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, server, backup, now, v.node, version, connection); err != nil {
			return err
		}
		if err := s.queueOperationTx(ctx, tx, v, repo, "compare", id, "", now.Add(time.Minute)); err != nil {
			return err
		}
		out = openapi.BackupComparison{Id: id, BackupId: backup, State: "pending", CreatedAt: now}
		return nil
	})
	return out, err
}

func validComparisonName(name string, jar bool) bool {
	if name == "" || name == "." || name == ".." || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsRune(name, '/') {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return false
		}
	}
	return !jar || len(name) >= 5 && strings.HasSuffix(name, ".jar")
}

// comparisonResult treats every daemon field as untrusted display-only data.
func comparisonResult(o *daemonv1.CompareBackupOutcome) (*openapi.BackupComparisonResult, error) {
	if o == nil || proto.Size(o) > 64<<10 || len(o.TopLevel) > 32 || len(o.JarsOnlyInBackup) > 32 || len(o.JarsOnlyInCurrent) > 32 || len(o.JarsChanged) > 32 {
		return nil, validation("/comparison")
	}
	validCounts := func(backup, current, changed, types, bb, cb uint64) bool {
		return backup <= 1000000 && current <= 1000000 && changed <= 1000000 && types <= changed && bb <= math.MaxInt64 && cb <= math.MaxInt64 && backup+changed <= 1000000 && current+changed <= 1000000
	}
	if !validCounts(o.OnlyInBackup, o.OnlyInCurrent, o.Changed, o.TypeChanged, o.BackupBytes, o.CurrentBytes) {
		return nil, validation("/comparison/counts")
	}
	r := &openapi.BackupComparisonResult{Complete: o.Complete, OnlyInBackup: comparisonInt(o.OnlyInBackup), OnlyInCurrent: comparisonInt(o.OnlyInCurrent), Changed: comparisonInt(o.Changed), TypeChanged: comparisonInt(o.TypeChanged), BackupBytes: comparisonInt(o.BackupBytes), CurrentBytes: comparisonInt(o.CurrentBytes), TopLevel: []openapi.BackupComparisonPath{}, JarsOnlyInBackup: []string{}, JarsOnlyInCurrent: []string{}, JarsChanged: []string{}}
	names := map[string]bool{}
	for _, p := range o.TopLevel {
		if p == nil || !validComparisonName(p.Name, false) || names[p.Name] || !validCounts(p.OnlyInBackup, p.OnlyInCurrent, p.Changed, p.TypeChanged, p.BackupBytes, p.CurrentBytes) || p.OnlyInBackup > o.OnlyInBackup || p.OnlyInCurrent > o.OnlyInCurrent || p.Changed > o.Changed || p.TypeChanged > o.TypeChanged || p.BackupBytes > o.BackupBytes || p.CurrentBytes > o.CurrentBytes {
			return nil, validation("/comparison/top_level")
		}
		names[p.Name] = true
		r.TopLevel = append(r.TopLevel, openapi.BackupComparisonPath{Name: p.Name, Directory: p.Directory, OnlyInBackup: comparisonInt(p.OnlyInBackup), OnlyInCurrent: comparisonInt(p.OnlyInCurrent), Changed: comparisonInt(p.Changed), TypeChanged: comparisonInt(p.TypeChanged), BackupBytes: comparisonInt(p.BackupBytes), CurrentBytes: comparisonInt(p.CurrentBytes)})
	}
	for i, list := range [][]string{o.JarsOnlyInBackup, o.JarsOnlyInCurrent, o.JarsChanged} {
		for j, name := range list {
			if !validComparisonName(name, true) || j > 0 && list[j-1] > name {
				return nil, validation("/comparison/jars")
			}
		}
		switch i {
		case 0:
			r.JarsOnlyInBackup = append(r.JarsOnlyInBackup, list...)
		case 1:
			r.JarsOnlyInCurrent = append(r.JarsOnlyInCurrent, list...)
		case 2:
			r.JarsChanged = append(r.JarsChanged, list...)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<10 {
		return nil, validation("/comparison")
	}
	return r, nil
}

// comparisonInt keeps the narrowing conversion safe at its own boundary.
// comparisonResult rejects overflow before constructing any public value.
func comparisonInt(n uint64) int64 {
	if n > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}
