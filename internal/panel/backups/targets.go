package backups

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/backups/gatewayctl"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
)

// TargetInput is a full validated target definition. Secret never enters its
// public view or the job arguments.
type TargetInput struct {
	ExpectedConfigVersion          int64
	Name                           string
	Kind                           openapi.BackupTargetKind
	Root                           *string
	S3                             *openapi.BackupTargetS3
	Secret                         secret.Secret
	GatewayURL                     *string
	CAPEM                          *string
	AllowPrivateNetwork, IsDefault bool
	MaxBytes, MinFreeBytes         *int64
}

// Target includes private configuration for jobs only; handlers return View.
type Target struct {
	RefusalJournalID   string
	RefusalAckSequence int64
	View               openapi.BackupTarget
	CA                 string
	Credential         []byte
	SavedAddresses     []string
	ConfigVersion      int64
	Revision           int64
	UploadedAtStart    int64
}

// Gateway performs gateway effects after the database transaction commits.
type Gateway interface {
	Probe(context.Context, Target) error
	Sync(context.Context, Target, []Credential) error
}

// Credential contains only the repository's own gateway access and budget.
type Credential struct {
	RepositoryID    string
	Password        secret.Secret
	Previous        secret.Secret
	Bound, Used     int64
	UploadedAtStart int64
}

func safeText(v string, max int) bool {
	return utf8.ValidString(v) && len(v) > 0 && utf8.RuneCountInString(v) <= max && strings.IndexFunc(v, unicode.IsControl) < 0
}

// ValidateTarget rejects malformed paths, URLs and material before persistence.
func ValidateTarget(in TargetInput) error {
	if !safeText(in.Name, 191) {
		return validation("/name")
	}
	if !in.Kind.Valid() {
		return validation("/kind")
	}
	if in.Root != nil && len(*in.Root) > 4096 {
		return validation("/root")
	}
	if in.GatewayURL != nil && len(*in.GatewayURL) > 2048 {
		return validation("/gateway_url")
	}
	if in.CAPEM != nil && len(*in.CAPEM) > 16384 {
		return validation("/gateway_ca_pem")
	}
	if in.MaxBytes != nil && *in.MaxBytes < 1<<30 {
		return validation("/max_bytes")
	}
	if in.MinFreeBytes != nil && *in.MinFreeBytes < 0 {
		return validation("/min_free_bytes")
	}
	if in.Kind == openapi.GatewayDisk {
		if in.Root == nil || !filepath.IsAbs(*in.Root) || filepath.Clean(*in.Root) != *in.Root || strings.ContainsRune(*in.Root, 0) {
			return validation("/root")
		}
	}
	if in.Kind == openapi.GatewayS3 {
		if in.S3 == nil {
			return validation("/s3")
		}
		if len(in.S3.Endpoint) > 2048 || len(in.S3.Prefix) > 1024 || len(in.S3.Region) > 32 {
			return validation("/s3")
		}
		u, err := url.Parse(in.S3.Endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return validation("/s3/endpoint")
		}
		if !safeText(in.S3.Bucket, 255) || strings.ContainsAny(in.S3.Bucket, "/\\") || in.S3.Region != "" && !regexp.MustCompile(`^[a-z0-9-]{1,32}$`).MatchString(in.S3.Region) || !safeText(in.S3.AccessKeyId, 256) {
			return validation("/s3")
		}
		if strings.ContainsAny(in.S3.Prefix, "\\\x00\r\n") || strings.HasPrefix(in.S3.Prefix, "/") || strings.HasSuffix(in.S3.Prefix, "/") {
			return validation("/s3/prefix")
		}
		for _, p := range strings.Split(in.S3.Prefix, "/") {
			if p == "." || p == ".." {
				return validation("/s3/prefix")
			}
		}
	}
	if in.Kind != openapi.NodeLocal {
		if in.GatewayURL == nil {
			return validation("/gateway_url")
		}
		u, err := url.Parse(*in.GatewayURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Path, "..") {
			return validation("/gateway_url")
		}
	}
	if in.CAPEM != nil && *in.CAPEM != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(*in.CAPEM)) {
			return validation("/gateway_ca_pem")
		}
	}
	return nil
}

const targetColumns = `t.id,t.name,t.kind,t.root,t.s3,t.s3_credentials,t.gateway_url,coalesce(t.gateway_ca_pem,''),t.allow_private_network,t.is_default,t.max_bytes,t.min_free_bytes,t.used_bytes,t.used_measured_at,t.created_at,t.gateway_revision,t.uploaded_at_measure_start,t.gateway_config_version,t.resolved_addresses,t.refusal_journal_id,t.refusal_ack_sequence,
 ARRAY(SELECT node_id FROM backups.target_nodes WHERE target_id=t.id ORDER BY node_id),
 (SELECT count(*) FROM backups.repositories WHERE target_id=t.id)`

func scanTarget(row pgx.Row) (Target, error) {
	var t Target
	var s3 []byte
	v := &t.View
	err := row.Scan(&v.Id, &v.Name, &v.Kind, &v.Root, &s3, &t.Credential, &v.GatewayUrl, &t.CA, &v.AllowPrivateNetwork, &v.IsDefault, &v.MaxBytes, &v.MinFreeBytes, &v.UsedBytes, &v.UsedMeasuredAt, &v.CreatedAt, &t.Revision, &t.UploadedAtStart, &t.ConfigVersion, &t.SavedAddresses, &t.RefusalJournalID, &t.RefusalAckSequence, &v.NodeIds, &v.RepositoryCount)
	if err != nil {
		return t, domainError(err)
	}
	if s3 != nil {
		v.S3 = &openapi.BackupTargetS3{}
		if err := json.Unmarshal(s3, v.S3); err != nil {
			return t, err
		}
		v.S3.HasSecret = len(t.Credential) > 0
	}
	if b, _ := pem.Decode([]byte(t.CA)); b != nil {
		sum := sha256.Sum256(b.Bytes)
		s := hex.EncodeToString(sum[:])
		v.GatewayCaFingerprint = &s
	}
	v.Protected = v.Kind != openapi.NodeLocal
	return t, nil
}

// Target reads a target through the caller's transaction when supplied.
func (s *Service) Target(ctx context.Context, q db.DBTX, id string) (Target, error) {
	if !ids.Valid(ids.BackupTarget, id) {
		return Target{}, missing()
	}
	if q == nil {
		q = s.Pool
	}
	return scanTarget(q.QueryRow(ctx, `SELECT `+targetColumns+` FROM backups.targets t WHERE t.id=$1`, id))
}

// ListTargets returns public target views in stable identifier order.
func (s *Service) ListTargets(ctx context.Context, subj authz.Subject) ([]openapi.BackupTarget, error) {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsRead); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+targetColumns+` FROM backups.targets t ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []openapi.BackupTarget{}
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t.View)
	}
	return out, rows.Err()
}

// GetTarget checks permission before revealing existence.
func (s *Service) GetTarget(ctx context.Context, subj authz.Subject, id string) (Target, error) {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsRead); err != nil {
		return Target{}, err
	}
	return s.Target(ctx, nil, id)
}

// SaveTarget creates or updates the target and queues its gateway sync atomically.
// id is empty for creation. The default's partial unique index resolves races.
func (s *Service) SaveTarget(ctx context.Context, subj authz.Subject, id string, in TargetInput) (openapi.BackupTarget, error) {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsManage); err != nil {
		return openapi.BackupTarget{}, err
	}
	if err := ValidateTarget(in); err != nil {
		return openapi.BackupTarget{}, err
	}
	// SPEC-0012 D57: the panel writes below a gateway_disk root, and
	// halvo.service may only write below these bases.
	if in.Kind == openapi.GatewayDisk {
		bases := s.DiskRootBases
		if bases == nil {
			bases = gatewayctl.DiskRootBases()
		}
		if !gatewayctl.UnderBases(*in.Root, bases) {
			return openapi.BackupTarget{}, validation("/root")
		}
	}
	var addresses []string
	if in.Kind == openapi.GatewayS3 && s.ValidateEndpoint != nil {
		cfg, err := s3ProxyConfig(in.S3.Endpoint, in.S3.Bucket, s3Lookup(in.S3.PathStyle))
		if err != nil {
			return openapi.BackupTarget{}, err
		}
		endpoints, err := safehttp.ProxyEndpoints(cfg)
		if err != nil {
			return openapi.BackupTarget{}, validation("/s3/endpoint")
		}
		seen := map[string]bool{}
		for _, endpoint := range endpoints {
			resolved, err := s.ValidateEndpoint(ctx, endpoint, in.AllowPrivateNetwork)
			if err != nil {
				return openapi.BackupTarget{}, validation("/s3/endpoint")
			}
			for _, address := range resolved {
				if !seen[address] {
					seen[address] = true
					addresses = append(addresses, address)
				}
			}
		}
	}
	if addresses == nil {
		addresses = []string{}
	}
	create := id == ""
	if create {
		id = ids.New(ids.BackupTarget)
	}
	var sealed []byte
	var err error
	if !in.Secret.IsZero() {
		sealed, err = s.seal("target/"+id, in.Secret)
		if err != nil {
			return openapi.BackupTarget{}, err
		}
	}
	var s3 []byte
	if in.Kind == openapi.GatewayS3 && in.S3 != nil {
		s3, err = json.Marshal(in.S3)
		if err != nil {
			return openapi.BackupTarget{}, err
		}
	}
	var changed []string
	err = db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		// Review R1 (re-check N3): two targets never share or nest their
		// roots. Every gateway_disk save takes the same transaction lock
		// first and checks the committed roots under it, so concurrent
		// creates and updates cannot both pass.
		if in.Kind == openapi.GatewayDisk {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('backups.disk-roots',0))`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT root FROM backups.targets WHERE kind = 'gateway_disk' AND id <> $1 AND root IS NOT NULL`, id)
			if err != nil {
				return err
			}
			others, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if gatewayctl.Overlaps(*in.Root, others) {
				return validation("/root")
			}
		}
		if create {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('backups.target-limit',0))`); err != nil {
				return err
			}
			var count int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM backups.targets`).Scan(&count); err != nil {
				return err
			}
			if count >= 1000 {
				return problem.New(apierrors.Conflict, "The instance has reached its backup target limit.")
			}
		}
		if !create {
			var kind string
			if err := tx.QueryRow(ctx, `SELECT kind FROM backups.targets WHERE id=$1 FOR UPDATE`, id).Scan(&kind); err != nil {
				return domainError(err)
			}
			old, err := s.Target(ctx, tx, id)
			if err != nil {
				return err
			}
			if in.ExpectedConfigVersion != 0 && in.ExpectedConfigVersion != old.ConfigVersion {
				return problem.New(apierrors.Conflict, "The target changed; reload it before updating.")
			}
			if kind != string(in.Kind) && old.View.RepositoryCount > 0 {
				return problem.New(apierrors.Conflict, "A target with repositories cannot change kind.")
			}
			if old.View.RepositoryCount > 0 {
				root := func(v *string) string {
					if v == nil {
						return ""
					}
					return *v
				}
				changed := root(old.View.Root) != root(in.Root)
				if old.View.S3 != nil && in.S3 != nil {
					changed = changed || old.View.S3.Endpoint != in.S3.Endpoint || old.View.S3.Bucket != in.S3.Bucket || old.View.S3.Prefix != in.S3.Prefix
				}
				if changed {
					return problem.New(apierrors.Conflict, "A target with repositories cannot change its storage location.")
				}
			}
			if sealed == nil && kind == string(in.Kind) {
				sealed = old.Credential
			}
			changed = targetChanges(old.View, in)
		}
		if in.Kind != openapi.GatewayS3 {
			sealed = nil
		}
		if in.Kind == openapi.GatewayS3 && len(sealed) == 0 {
			return validation("/s3/secret_access_key")
		}
		if create {
			_, err = tx.Exec(ctx, `INSERT INTO backups.targets(id,name,kind,root,s3,s3_credentials,gateway_url,gateway_ca_pem,allow_private_network,is_default,max_bytes,min_free_bytes,created_at,resolved_addresses)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, id, in.Name, in.Kind, in.Root, s3, sealed, in.GatewayURL, in.CAPEM, in.AllowPrivateNetwork, in.IsDefault, in.MaxBytes, in.MinFreeBytes, s.Clock.Now(), addresses)
		} else {
			_, err = tx.Exec(ctx, `UPDATE backups.targets SET name=$2,kind=$3,root=$4,s3=$5,s3_credentials=$6,gateway_url=$7,gateway_ca_pem=$8,allow_private_network=$9,is_default=$10,max_bytes=$11,min_free_bytes=$12,gateway_config_version=gateway_config_version+1,resolved_addresses=$13 WHERE id=$1`, id, in.Name, in.Kind, in.Root, s3, sealed, in.GatewayURL, in.CAPEM, in.AllowPrivateNetwork, in.IsDefault, in.MaxBytes, in.MinFreeBytes, addresses)
		}
		if err != nil {
			return domainError(err)
		}
		if err := s.enqueue(ctx, tx, JobArgs{Operation: "gateway_sync", TargetID: id}); err != nil {
			return err
		}
		// SPEC-0008 D5: admin:backup_target.create with the name, or
		// admin:backup_target.update with the changed field names.
		if create {
			p, err := activity.Properties(genactivity.AdminBackupTargetCreateProperties{Name: in.Name})
			if err != nil {
				return err
			}
			return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminBackupTargetCreate, p, subject("backup_target", id))
		}
		if len(changed) == 0 {
			return nil
		}
		p, err := activity.Properties(genactivity.AdminBackupTargetUpdateProperties{Changed: changed})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminBackupTargetUpdate, p, subject("backup_target", id))
	})
	if err != nil {
		return openapi.BackupTarget{}, err
	}
	t, err := s.Target(ctx, nil, id)
	return t.View, err
}

// DeleteTarget refuses to remove evidence or orphaned repositories.
func (s *Service) DeleteTarget(ctx context.Context, subj authz.Subject, id string) error {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsManage); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM backups.targets WHERE id=$1 FOR UPDATE`, id).Scan(&name); err != nil {
			return domainError(err)
		}
		var count int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM backups.repositories WHERE target_id=$1`, id).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return problem.New(apierrors.BackupTargetInUse, "The target still has repositories.")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM backups.target_nodes WHERE target_id=$1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM backups.targets WHERE id=$1`, id); err != nil {
			return err
		}
		p, err := activity.Properties(genactivity.AdminBackupTargetDeleteProperties{Name: name})
		if err != nil {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminBackupTargetDelete, p, subject("backup_target", id))
	})
}

// BindTarget affects only newly created repositories, never moves old data.
func (s *Service) BindTarget(ctx context.Context, subj authz.Subject, node string, target *string) error {
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsManage); err != nil {
		return err
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT id FROM infra.nodes WHERE id=$1 FOR NO KEY UPDATE`, node).Scan(&locked); err != nil {
			return domainError(err)
		}
		if target == nil {
			tag, err := tx.Exec(ctx, `DELETE FROM backups.target_nodes WHERE node_id=$1`, node)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			// SPEC-0008 D56: an unbinding has only the node subject.
			return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeBackupTarget, map[string]any{}, subject("node", node))
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM backups.targets WHERE id=$1 FOR UPDATE`, *target).Scan(&locked); err != nil {
			return domainError(err)
		}
		if _, err := s.Target(ctx, tx, *target); err != nil {
			return err
		}
		var bindings int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM backups.target_nodes WHERE target_id=$1 AND node_id<>$2`, *target, node).Scan(&bindings); err != nil {
			return err
		}
		if bindings >= 10000 {
			return problem.New(apierrors.Conflict, "The target has reached its node binding limit.")
		}
		tag, err := tx.Exec(ctx, `INSERT INTO backups.target_nodes(node_id,target_id) VALUES($1,$2) ON CONFLICT(node_id) DO UPDATE SET target_id=excluded.target_id WHERE target_nodes.target_id<>excluded.target_id`, node, *target)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeBackupTarget, map[string]any{}, subject("node", node), subject("backup_target", *target))
	})
}

// TestTarget reports only a catalog code, never a gateway's raw error/response.
func (s *Service) TestTarget(ctx context.Context, subj authz.Subject, id string) (openapi.BackupTargetTestResult, error) {
	// A write (admin.backup_targets.manage), not the read of GetTarget.
	if err := s.check(ctx, subj, permissions.AdminBackupTargetsManage); err != nil {
		return openapi.BackupTargetTestResult{}, err
	}
	t, err := s.Target(ctx, nil, id)
	if err != nil {
		return openapi.BackupTargetTestResult{}, err
	}
	if s.Gateway == nil || s.Gateway.Probe(ctx, t) != nil {
		return openapi.BackupTargetTestResult{}, unavailable()
	}
	return openapi.BackupTargetTestResult{Ok: true, Detail: "The backup target is reachable."}, nil
}

// targetChanges names the fields an update changes (D3: names, never
// values; a supplied secret counts as a credential change).
func targetChanges(old openapi.BackupTarget, in TargetInput) []string {
	str := func(v *string) string {
		if v == nil {
			return ""
		}
		return *v
	}
	num := func(v *int64) int64 {
		if v == nil {
			return -1
		}
		return *v
	}
	s3Changed := (old.S3 == nil) != (in.S3 == nil)
	if old.S3 != nil && in.S3 != nil {
		o, n := *old.S3, *in.S3
		o.HasSecret, n.HasSecret = false, false
		s3Changed = o != n
	}
	return activity.Changed(
		activity.Field("name", old.Name != in.Name),
		activity.Field("kind", old.Kind != in.Kind),
		activity.Field("root", str(old.Root) != str(in.Root)),
		activity.Field("s3", s3Changed),
		activity.Field("s3_secret", !in.Secret.IsZero()),
		activity.Field("gateway_url", str(old.GatewayUrl) != str(in.GatewayURL)),
		activity.Field("gateway_ca_pem", fingerprint(str(in.CAPEM)) != str(old.GatewayCaFingerprint)),
		activity.Field("allow_private_network", old.AllowPrivateNetwork != in.AllowPrivateNetwork),
		activity.Field("is_default", old.IsDefault != in.IsDefault),
		activity.Field("max_bytes", num(old.MaxBytes) != num(in.MaxBytes)),
		activity.Field("min_free_bytes", num(old.MinFreeBytes) != num(in.MinFreeBytes)),
	)
}

// fingerprint is the view's gateway CA fingerprint of a PEM ("" if none).
func fingerprint(caPEM string) string {
	b, _ := pem.Decode([]byte(caPEM))
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b.Bytes)
	return hex.EncodeToString(sum[:])
}
