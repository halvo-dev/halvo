package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"regexp"
	"slices"

	openapi "github.com/halvo/halvo/gen/openapi"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// Bounds of the payload (SPEC-0010 D59).
const (
	MaxPayloadBytes = 64 << 10
	MaxNodes        = 200
)

// setAtSend are the lengths of instance_id and sent_at, which a preview has
// empty and the bound counts as set.
const setAtSend = len("00000000-0000-4000-8000-000000000000") + len("2006-01-02T15:00:00Z")

// payload collects the next payload, with instance_id and sent_at empty. The
// same data always gives the same payload.
func (s *Service) payload(ctx context.Context, q db.DBTX) (openapi.TelemetryPayloadV1, error) {
	p := openapi.TelemetryPayloadV1{Schema: openapi.TelemetrySchemaV1,
		Panel: openapi.TelemetryPanel{Version: versionOf(s.Panel.Version), OsFamily: oneOf(osFamilies, s.Panel.OSFamily), Arch: oneOf(architectures, s.Panel.Arch)}}
	var bytesOfBackups int64
	c := &p.Counts
	if err := q.QueryRow(ctx, `SELECT current_setting('server_version_num')::int / 10000,
(SELECT count(*) FROM infra.nodes WHERE public_key IS NOT NULL AND decommissioned_at IS NULL),
(SELECT count(*) FROM infra.nodes WHERE public_key IS NOT NULL AND decommissioned_at IS NULL AND macvlan_subnet IS NOT NULL),
(SELECT count(*) FROM servers.servers), (SELECT count(*) FROM servers.servers WHERE suspended_at IS NOT NULL),
(SELECT count(*) FROM auth.users), (SELECT count(*) FROM auth.users WHERE root_admin),
(SELECT count(*) FROM eggs.eggs),
(SELECT count(*) FROM infra.allocations), (SELECT count(*) FROM infra.allocations WHERE server_id IS NOT NULL),
(SELECT count(*) FROM backups.backups WHERE state = 'succeeded' AND deleted_at IS NULL),
(SELECT coalesce(sum(total_bytes), 0)::bigint FROM backups.backups WHERE state = 'succeeded' AND deleted_at IS NULL),
(SELECT count(*) FROM infra.mounts), (SELECT count(*) FROM databases.hosts)`).
		Scan(&p.Panel.PostgresMajor, &c.Nodes, &p.Features.MacvlanNodes, &c.Servers, &c.ServersSuspended, &c.Users, &c.RootAdmins, &c.Eggs,
			&c.Allocations, &c.AllocationsUsed, &c.Backups, &bytesOfBackups, &c.Mounts, &c.DatabaseHosts); err != nil {
		return p, fmt.Errorf("telemetry: counts: %w", err)
	}
	c.BackupBytesBucket = gibBucket(bytesOfBackups)
	if err := s.features(ctx, q, &p.Features); err != nil {
		return p, err
	}
	nodes, err := nodesOf(ctx, q)
	if err != nil {
		return p, err
	}
	p.Nodes, err = fitting(p, nodes)
	return p, err
}

func (s *Service) features(ctx context.Context, q db.DBTX, f *openapi.TelemetryFeatures) error {
	var captcha, mfa, avatars string
	for _, v := range []struct {
		to  *string
		key gensettings.Key
	}{{&captcha, gensettings.AuthCaptcha}, {&mfa, gensettings.AuthMfaRequired}, {&avatars, gensettings.AppAvatarsProvider}} {
		var err error
		if *v.to, err = s.Settings.String(ctx, q, v.key); err != nil {
			return err
		}
	}
	f.Captcha, f.MfaRequired, f.AvatarProvider = openapi.TelemetryFeaturesCaptcha(captcha), openapi.TelemetryFeaturesMfaRequired(mfa), openapi.TelemetryFeaturesAvatarProvider(avatars)
	if !f.Captcha.Valid() || !f.MfaRequired.Valid() || !f.AvatarProvider.Valid() {
		return errors.New("telemetry: a setting has a value outside the schema")
	}
	var kinds []string
	if err := q.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT kind), '{}') FROM auth.identity_providers WHERE enabled`).Scan(&kinds); err != nil {
		return fmt.Errorf("telemetry: identity providers: %w", err)
	}
	slices.Sort(kinds)
	f.IdpKinds = []openapi.IdentityProviderKind{}
	for _, k := range kinds {
		if kind := openapi.IdentityProviderKind(k); kind.Valid() {
			f.IdpKinds = append(f.IdpKinds, kind)
		}
	}
	return nil
}

// nodesOf returns the canonical JSON of every enrolled node, sorted. The text
// comes from the nodes, so only a version and a known platform are taken
// over. A daemon reports neither the version of cgroups nor
// the storage driver: they stay unknown (0 and empty).
func nodesOf(ctx context.Context, q db.DBTX) ([][]byte, error) {
	rows, err := q.Query(ctx, `SELECT coalesce(daemon_version, ''), coalesce(contract_version, ''), coalesce(docker_version, ''),
coalesce(runtime_versions ->> 'runc', ''), coalesce(system_kernel, ''), coalesce(system_arch, ''), coalesce(system_os, ''),
greatest(coalesce(cpu_count, 0), 0), greatest(coalesce(memory_bytes, 0), 0)
FROM infra.nodes WHERE public_key IS NOT NULL AND decommissioned_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("telemetry: nodes: %w", err)
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var n openapi.TelemetryNode
		var kernel string
		var memory int64
		if err := rows.Scan(&n.DaemonVersion, &n.ContractVersion, &n.DockerVersion, &n.RuncVersion, &kernel, &n.Arch, &n.OsFamily, &n.CpuCount, &memory); err != nil {
			return nil, fmt.Errorf("telemetry: nodes: %w", err)
		}
		n.DaemonVersion, n.ContractVersion, n.DockerVersion = versionOf(n.DaemonVersion), contractOf(n.ContractVersion), versionOf(n.DockerVersion)
		n.RuncVersion, n.Arch, n.OsFamily = versionOf(n.RuncVersion), oneOf(architectures, n.Arch), oneOf(osFamilies, n.OsFamily)
		n.KernelMajorMinor, n.MemoryGibBucket = kernelOf(kernel), gibBucket(memory)
		raw, err := canonical(n)
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	slices.SortFunc(out, bytes.Compare)
	return out, rows.Err()
}

// fitting returns the first MaxNodes of the sorted nodes, without the last
// ones that would bring the payload p over MaxPayloadBytes when it is sent.
func fitting(p openapi.TelemetryPayloadV1, sorted [][]byte) ([]openapi.TelemetryNode, error) {
	p.Nodes = []openapi.TelemetryNode{}
	empty, err := canonical(p)
	if err != nil {
		return nil, err
	}
	size := len(empty) + setAtSend
	for i, raw := range sorted[:min(len(sorted), MaxNodes)] {
		if size += len(raw); i > 0 {
			size++ // the comma
		}
		if size > MaxPayloadBytes {
			break
		}
		var n openapi.TelemetryNode
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, fmt.Errorf("telemetry: node: %w", err)
		}
		p.Nodes = append(p.Nodes, n)
	}
	return p.Nodes, nil
}

// canonical is the JSON that is sent, shown by the CLI and hashed: no white
// space, the members of every object sorted by name.
func canonical(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("telemetry: encode: %w", err)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return nil, fmt.Errorf("telemetry: encode: %w", err)
	}
	if raw, err = json.Marshal(tree); err != nil { // sorts the members of a map
		return nil, fmt.Errorf("telemetry: encode: %w", err)
	}
	return raw, nil
}

func hashOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// A node reports its versions, its system and its architecture itself, and a
// node is not trusted (SPEC-0010 D59: no host name, no address, no token). Only
// what the grammars and lists below hold is taken over.
var (
	// versionText is a version of two or three numbers with the suffixes that
	// Halvo, Docker, runc and the packages of Debian and Ubuntu use.
	versionText = regexp.MustCompile(`^v?[0-9]{1,4}\.[0-9]{1,4}(?:\.[0-9]{1,4})?` +
		`(?:-(?:alpha|beta|rc|dev|ce|ee)(?:[.-]?[0-9]{1,4})?)?` +
		`(?:\+(?:dfsg|ds|azure-)[0-9]{1,3}|-[0-9]{1,2}ubuntu[0-9]{1,2}(?:\.[0-9]{1,2}){0,2}(?:~[0-9]{2}\.[0-9]{2}(?:\.[0-9]{1,2})?)?)?$`)
	contractText = regexp.MustCompile(`^v[0-9]{1,3}\.[0-9]{1,4}$`)
	// kernelRelease starts with the version of a kernel. Four numbers in a row
	// would be an IP address.
	kernelRelease = regexp.MustCompile(`^([0-9]{1,2}\.[0-9]{1,3})(?:\.[0-9]{1,3})?(?:[^0-9.].*)?$`)

	osFamilies = []string{"alpine", "arch", "centos", "darwin", "debian", "fedora", "linux", "opensuse", "rhel", "suse", "ubuntu"}
	// architectures are names of GOARCH.
	architectures = []string{"386", "amd64", "arm", "arm64", "loong64", "ppc64le", "riscv64", "s390x"}
)

// devVersion is the version of a build that is not a release.
const devVersion = "dev"

func versionOf(s string) string {
	if s == devVersion || versionText.MatchString(s) {
		return s
	}
	return ""
}

func contractOf(s string) string { return contractText.FindString(s) }

// kernelOf is the major and minor version of a kernel release.
func kernelOf(s string) string {
	if m := kernelRelease.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func oneOf(list []string, s string) string {
	if slices.Contains(list, s) {
		return s
	}
	return ""
}

// gibBucket is n bytes in GiB, rounded up to a power of 2; 0 for none.
func gibBucket(n int64) int {
	if n <= 0 {
		return 0
	}
	gib := uint64(n-1)>>30 + 1
	return 1 << bits.Len64(gib-1)
}
