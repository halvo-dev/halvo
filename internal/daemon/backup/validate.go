package backup

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/recovery"
	"google.golang.org/protobuf/proto"
)

var hexID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var keyID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
var fingerprint = regexp.MustCompile(`^[0-9a-f]{32}$`)
var tokenJTI = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

func invalid() error { return runtime.Failure("validation_failed") }
func validSecret(s string) bool {
	return len(s) > 0 && len(s) <= 4096 && !strings.ContainsAny(s, "\x00\r\n")
}

func validateRepository(r *daemonv1.RepositoryAccess, local bool) error {
	if r == nil || !ids.Valid(ids.BackupRepository, r.GetRepositoryId()) || !validSecret(r.GetPassword()) || len(r.GetCaPem()) > 16<<10 {
		return invalid()
	}
	if r.GetKind() == daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL {
		if r.GetUrl() != "" || r.GetUser() != "" || r.GetCredential() != "" || len(r.GetCaPem()) != 0 {
			return invalid()
		}
		return nil
	}
	if local || r.GetKind() != daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY || r.GetUser() != r.GetRepositoryId() || !validSecret(r.GetCredential()) {
		return invalid()
	}
	u, e := url.Parse(r.GetUrl())
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !strings.HasSuffix(u.Path, "/"+r.GetRepositoryId()+"/") || path.Clean(u.Path)+"/" != u.Path {
		return invalid()
	}
	return nil
}

func recoveryFile(b []byte, repo, fp string) error {
	var f recovery.File
	if len(b) == 0 || json.Unmarshal(b, &f) != nil || f.RepositoryId != repo || (fp != "" && f.RecipientFingerprint != fp) {
		return invalid()
	}
	return nil
}

// Management returns the repository and the hard maximum execution duration
// of a node-local command. The implicit lease is identified by command_id;
// expires_at is both its deadline and its admission expiry.
func Management(c *daemonv1.Command) (*daemonv1.RepositoryAccess, time.Duration, error) {
	if c == nil {
		return nil, 0, invalid()
	}
	var r *daemonv1.RepositoryAccess
	budget := 10 * time.Minute
	switch v := c.GetAction().(type) {
	case *daemonv1.Command_InitRepository:
		x := v.InitRepository
		r = x.GetRepository()
		if x == nil || (x.GetRecoveryPassword() == "") != (len(x.GetRecoveryFile()) == 0) {
			return nil, 0, invalid()
		}
		if len(x.GetRecoveryFile()) > 0 && (!validSecret(x.GetRecoveryPassword()) || recoveryFile(x.GetRecoveryFile(), r.GetRepositoryId(), "") != nil) {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_AddRecoveryKey:
		x := v.AddRecoveryKey
		r = x.GetRepository()
		if x == nil || !ids.Valid(ids.RecoveryRotation, x.GetRotationId()) || !validSecret(x.GetNewPassword()) || recoveryFile(x.GetNewFile(), r.GetRepositoryId(), "") != nil {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_RemoveKey:
		x := v.RemoveKey
		r = x.GetRepository()
		if x == nil || !keyID.MatchString(x.GetKeyId()) {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_WriteRecoveryFile:
		x := v.WriteRecoveryFile
		r = x.GetRepository()
		if x == nil || !fingerprint.MatchString(x.GetFingerprint()) || recoveryFile(x.GetFile(), r.GetRepositoryId(), x.GetFingerprint()) != nil {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_RemoveRecoveryFile:
		x := v.RemoveRecoveryFile
		r = x.GetRepository()
		if x == nil || !fingerprint.MatchString(x.GetFingerprint()) || !ids.Valid(ids.RecoveryRotation, x.GetRotationId()) {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_ForgetSnapshots:
		x := v.ForgetSnapshots
		r = x.GetRepository()
		budget = 30 * time.Minute
		if x == nil || len(x.GetSnapshotIds()) == 0 || len(x.GetSnapshotIds()) > 1000 {
			return nil, 0, invalid()
		}
		for _, id := range x.GetSnapshotIds() {
			if !hexID.MatchString(id) {
				return nil, 0, invalid()
			}
		}
	case *daemonv1.Command_PruneRepository:
		r = v.PruneRepository.GetRepository()
		budget = 6 * time.Hour
	case *daemonv1.Command_UnlockRepository:
		r = v.UnlockRepository.GetRepository()
		budget = 5 * time.Minute
	case *daemonv1.Command_DeleteRepository:
		r = v.DeleteRepository.GetRepository()
		budget = 2 * time.Hour
	case *daemonv1.Command_RepositoryStats:
		x := v.RepositoryStats
		r = x.GetRepository()
		if x == nil {
			return nil, 0, invalid()
		}
		switch x.GetMode() {
		case daemonv1.StatsMode_STATS_MODE_RAW_DATA:
			if x.GetSnapshotId() != "" {
				return nil, 0, invalid()
			}
		case daemonv1.StatsMode_STATS_MODE_RESTORE_SIZE:
			if !hexID.MatchString(x.GetSnapshotId()) {
				return nil, 0, invalid()
			}
		default:
			return nil, 0, invalid()
		}
	case *daemonv1.Command_SampleRestore:
		x := v.SampleRestore
		r = x.GetRepository()
		budget = 6 * time.Hour
		if x == nil || !hexID.MatchString(x.GetSnapshotId()) || x.GetMaxFiles() > 64 || x.GetMaxBytes() > 256<<20 {
			return nil, 0, invalid()
		}
	case *daemonv1.Command_ListSnapshots:
		x := v.ListSnapshots
		r = x.GetRepository()
		if x == nil || x.GetLimit() < 1 || x.GetLimit() > 1000 || len(x.GetCursor()) > 256 || len(x.GetTag()) > 512 || strings.ContainsAny(x.GetTag(), "\x00\r\n") {
			return nil, 0, invalid()
		}
	default:
		return nil, 0, nil
	}
	if err := validateRepository(r, true); err != nil {
		return nil, 0, err
	}
	return r, budget, nil
}

func Validate(c *daemonv1.Command) (string, string, uint64, error) {
	if c == nil || proto.Size(c) > 1<<20 || !ids.Valid(ids.Command, c.GetCommandId()) || c.GetExpiresAt() == nil || c.GetExpiresAt().CheckValid() != nil {
		return "", "", 0, invalid()
	}
	if b := c.GetBackupServer(); b != nil {
		if !ids.Valid(ids.Server, b.GetServerId()) || !ids.Valid(ids.Backup, b.GetBackupId()) || !ids.Valid(ids.BackupAttempt, b.GetAttemptId()) || b.GetGeneration() == 0 || validateRepository(b.GetRepository(), false) != nil || b.GetLease() == nil || !ids.Valid(ids.RepositoryLease, b.GetLease().GetLeaseId()) || b.GetLease().GetDurationSeconds() == 0 || b.GetLease().GetDurationSeconds() > 48*3600 || len(b.GetDescription()) == 0 || len(b.GetDescription()) > 256<<10 || !utf8.Valid(b.GetDescription()) || !json.Valid(b.GetDescription()) || b.GetUploadLimitKib() > 10000000 {
			return "", "", 0, invalid()
		}
		if _, e := Description(b.GetDescription()); e != nil {
			return "", "", 0, e
		}
		if _, err := TranslateIgnore(b.GetIgnored(), nil); err != nil {
			return "", "", 0, err
		}
		if b.GetInit() != nil {
			if b.GetRepository().GetKind() != daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL {
				return "", "", 0, invalid()
			}
			i := b.GetInit()
			if (i.GetRecoveryPassword() == "") != (len(i.GetRecoveryFile()) == 0) {
				return "", "", 0, invalid()
			}
			if len(i.GetRecoveryFile()) > 0 && (!validSecret(i.GetRecoveryPassword()) || recoveryFile(i.GetRecoveryFile(), b.GetRepository().GetRepositoryId(), "") != nil) {
				return "", "", 0, invalid()
			}
		}
		return b.GetServerId(), "backup", b.GetGeneration(), nil
	}
	if b := c.GetRestoreBackup(); b != nil {
		if !ids.Valid(ids.Server, b.GetServerId()) || !ids.Valid(ids.Backup, b.GetBackupId()) || !ids.Valid(ids.Restore, b.GetRestoreId()) || !hexID.MatchString(b.GetSnapshotId()) || validateRepository(b.GetRepository(), false) != nil || b.GetLease() == nil || !ids.Valid(ids.RepositoryLease, b.GetLease().GetLeaseId()) || b.GetLease().GetDurationSeconds() == 0 || b.GetLease().GetDurationSeconds() > 48*3600 || b.GetRestoreSize() == 0 || b.GetRestoreSize() > 1<<50 || b.GetDownloadLimitKib() > 10000000 || (b.GetMode() != daemonv1.RestoreMode_RESTORE_MODE_MERGE && b.GetMode() != daemonv1.RestoreMode_RESTORE_MODE_REPLACE) {
			return "", "", 0, invalid()
		}
		return b.GetServerId(), "restore", 0, nil
	}
	if b := c.GetPrepareBackupDownload(); b != nil {
		if !ids.Valid(ids.Server, b.GetServerId()) || !ids.Valid(ids.Backup, b.GetBackupId()) || !ids.Valid(ids.BackupDownload, b.GetDownloadId()) || !tokenJTI.MatchString(b.GetTokenJti()) || !hexID.MatchString(b.GetSnapshotId()) || validateRepository(b.GetRepository(), false) != nil || b.GetExpiresAt() == nil || b.GetExpiresAt().CheckValid() != nil || b.GetLease() == nil || !ids.Valid(ids.RepositoryLease, b.GetLease().GetLeaseId()) || b.GetLease().GetDurationSeconds() == 0 || b.GetLease().GetDurationSeconds() > 54*3600 || b.GetDownloadLimitKib() > 10000000 {
			return "", "", 0, invalid()
		}
		return b.GetServerId(), "download", 0, nil
	}
	if b := c.GetCompareBackup(); b != nil {
		// bcm is added to the shared ID catalog by the parallel panel task.
		// Validate the identical UUID suffix with a known prefix meanwhile.
		if !validComparisonID(b.GetComparisonId()) || !ids.Valid(ids.Server, b.GetServerId()) || !ids.Valid(ids.Backup, b.GetBackupId()) || !hexID.MatchString(b.GetSnapshotId()) || validateRepository(b.GetRepository(), false) != nil || b.GetLease() == nil || !ids.Valid(ids.RepositoryLease, b.GetLease().GetLeaseId()) || b.GetLease().GetDurationSeconds() == 0 || b.GetLease().GetDurationSeconds() > 54*3600 || b.GetMaxEntries() == 0 || b.GetMaxEntries() > 1_000_000 || b.GetDownloadLimitKib() > 10000000 {
			return "", "", 0, invalid()
		}
		return b.GetServerId(), "compare-backup", 0, nil
	}
	if d, ok := c.GetAction().(*daemonv1.Command_DropBackupExport); ok {
		if !ids.Valid(ids.Server, d.DropBackupExport.GetServerId()) || !ids.Valid(ids.Backup, d.DropBackupExport.GetBackupId()) {
			return "", "", 0, invalid()
		}
		return d.DropBackupExport.GetServerId(), "backup-management", 0, nil
	}
	if isProfileCommand(c) {
		// SPEC-0006 D122: node-scoped, no repository; one dispatch slot.
		if err := validateProfile(c); err != nil {
			return "", "", 0, err
		}
		return profileSlot, profileAction, 0, nil
	}
	r, _, err := Management(c)
	if err != nil {
		return "", "", 0, err
	}
	if r != nil {
		return r.GetRepositoryId(), "backup-management", 0, nil
	}
	return "", "", 0, nil
}

func validComparisonID(id string) bool {
	return strings.HasPrefix(id, "bcm_") && ids.Valid(ids.Command, "cmd_"+strings.TrimPrefix(id, "bcm_"))
}
