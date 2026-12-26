package nodesettings

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

const (
	UploadLimitField      = "upload_limit_mib"
	SFTPUserSessionsField = "sftp_max_sessions_per_user_server"
	SFTPPreAuthField      = "sftp_max_authenticating_connections_per_ip"
	SFTPKeyOnlyField      = "sftp_key_only"

	MaxUploadLimitMiB       = 1048576
	MaxSFTPUserSessions     = 128
	MaxSFTPPreAuth          = 256
	DefaultSFTPUserSessions = 4
	DefaultSFTPPreAuth      = 8
)

// UploadSFTP holds the desired upload and SFTP settings of a node.
type UploadSFTP struct {
	UploadLimitMiB   int32
	SFTPUserSessions int32
	SFTPPreAuth      int32
	SFTPKeyOnly      bool
}

var defaultUploadSFTP = UploadSFTP{SFTPUserSessions: DefaultSFTPUserSessions, SFTPPreAuth: DefaultSFTPPreAuth}

// UploadSFTPUpdate preserves fields with nil values.
type UploadSFTPUpdate struct {
	UploadLimitMiB   *int32
	SFTPUserSessions *int32
	SFTPPreAuth      *int32
	SFTPKeyOnly      *bool
}

func (u UploadSFTPUpdate) merge(settings UploadSFTP) UploadSFTP {
	if u.UploadLimitMiB != nil {
		settings.UploadLimitMiB = *u.UploadLimitMiB
	}
	if u.SFTPUserSessions != nil {
		settings.SFTPUserSessions = *u.SFTPUserSessions
	}
	if u.SFTPPreAuth != nil {
		settings.SFTPPreAuth = *u.SFTPPreAuth
	}
	if u.SFTPKeyOnly != nil {
		settings.SFTPKeyOnly = *u.SFTPKeyOnly
	}
	return settings
}

func (s UploadSFTP) changedFrom(old UploadSFTP) []string {
	var fields []string
	if s.UploadLimitMiB != old.UploadLimitMiB {
		fields = append(fields, UploadLimitField)
	}
	if s.SFTPUserSessions != old.SFTPUserSessions {
		fields = append(fields, SFTPUserSessionsField)
	}
	if s.SFTPPreAuth != old.SFTPPreAuth {
		fields = append(fields, SFTPPreAuthField)
	}
	if s.SFTPKeyOnly != old.SFTPKeyOnly {
		fields = append(fields, SFTPKeyOnlyField)
	}
	return fields
}

// Overrides returns the fields with non-default values.
func (s UploadSFTP) Overrides() []string { return s.changedFrom(defaultUploadSFTP) }

func (s UploadSFTP) validate() error {
	var fields []problem.FieldError
	if s.UploadLimitMiB < 0 || s.UploadLimitMiB > MaxUploadLimitMiB {
		fields = append(fields, problem.Field("/"+UploadLimitField, apierrors.ValidationFailed))
	}
	if s.SFTPUserSessions < 1 || s.SFTPUserSessions > MaxSFTPUserSessions {
		fields = append(fields, problem.Field("/"+SFTPUserSessionsField, apierrors.ValidationFailed))
	}
	if s.SFTPPreAuth < 1 || s.SFTPPreAuth > MaxSFTPPreAuth {
		fields = append(fields, problem.Field("/"+SFTPPreAuthField, apierrors.ValidationFailed))
	}
	if len(fields) > 0 {
		return problem.Validation(fields...)
	}
	return nil
}

// refuseUnsupported refuses non-default values that the node cannot apply.
func refuseUnsupported(overrides []string, version string, supported bool, unsupported []string) error {
	for _, field := range overrides {
		if !supported {
			p := problem.New(apierrors.FeatureUnavailable, "A non-default value for "+field+" requires a NodeLink "+version+" or newer Hello.")
			p.Reason = "node_outdated"
			return p
		}
		if slices.Contains(unsupported, field) {
			p := problem.New(apierrors.FeatureUnavailable, "The node reports that it cannot apply "+field+".")
			p.Reason = "feature_unavailable"
			return p
		}
	}
	return nil
}

// ReadUploadSFTP reads the stored values for the API view and the wire snapshot.
func ReadUploadSFTP(ctx context.Context, q db.DBTX, nodeID string) (UploadSFTP, error) {
	var s UploadSFTP
	err := q.QueryRow(ctx, `SELECT upload_limit_mib, sftp_max_sessions_per_user_server,
sftp_max_authenticating_connections_per_ip, sftp_key_only FROM infra.nodes WHERE id = $1`, nodeID).
		Scan(&s.UploadLimitMiB, &s.SFTPUserSessions, &s.SFTPPreAuth, &s.SFTPKeyOnly)
	return s, err
}

// SetUploadSFTPTx validates and stores the supplied settings under the caller's
// node lock. A changed revision queues delivery through the existing outbox.
func SetUploadSFTPTx(ctx context.Context, tx pgx.Tx, nodeID string, update UploadSFTPUpdate, supported bool, unsupported []string) ([]string, error) {
	requested := update.merge(defaultUploadSFTP)
	if err := requested.validate(); err != nil {
		return nil, err
	}
	if err := refuseUnsupported(requested.Overrides(), "v1.12", supported, unsupported); err != nil {
		return nil, err
	}
	old, err := ReadUploadSFTP(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	next := update.merge(old)
	changed := next.changedFrom(old)
	if len(changed) == 0 {
		return nil, nil
	}
	_, err = tx.Exec(ctx, `UPDATE infra.nodes SET upload_limit_mib = $2, sftp_max_sessions_per_user_server = $3,
sftp_max_authenticating_connections_per_ip = $4, sftp_key_only = $5, settings_revision = settings_revision + 1 WHERE id = $1`,
		nodeID, next.UploadLimitMiB, next.SFTPUserSessions, next.SFTPPreAuth, next.SFTPKeyOnly)
	return changed, err
}
