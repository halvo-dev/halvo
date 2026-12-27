package infra

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Bounds of the operator's node fields (contracts/openapi/panel.yaml
// NodeSettingsUpdate, TASK-0509).
const (
	MaxNodeDescriptionRunes     = 500
	maxSftpAliasBytes           = 253
	MaxCPUCapacityPercent       = 25600
	MaxCPUOverallocationPercent = 1000
)

// NodeProfile are the operator's fields of a node. They are panel-only.
type NodeProfile struct {
	Description *string
	// Public lets automatic placement use the node.
	Public bool
	// SftpAlias replaces the host of the public URL in the SFTP connection
	// details shown to users.
	SftpAlias *string
	// CPUCapacityPercent is 0 for a node without a CPU limit.
	CPUCapacityPercent       int32
	CPUOverallocationPercent int32
}

// NodeProfileUpdate changes a NodeProfile; nil keeps a value and an empty
// Description or SftpAlias clears it.
type NodeProfileUpdate struct {
	Description              *string
	Public                   *bool
	SftpAlias                *string
	CPUCapacityPercent       *int32
	CPUOverallocationPercent *int32
	// AdvertisedIPs replaces the advertised addresses (TASK-0580). A create
	// cannot set them.
	AdvertisedIPs *[]string
}

// validate returns u with a canonical alias and canonical addresses.
func (u NodeProfileUpdate) validate() (NodeProfileUpdate, error) {
	var fields []problem.FieldError
	bad := func(name string) { fields = append(fields, problem.Field("/"+name, apierrors.ValidationFailed)) }
	if d := u.Description; d != nil && (!utf8.ValidString(*d) || utf8.RuneCountInString(*d) > MaxNodeDescriptionRunes || strings.IndexFunc(*d, unicode.IsControl) >= 0) {
		bad("description")
	}
	if u.SftpAlias != nil && *u.SftpAlias != "" {
		if alias, ok := canonicalAlias(*u.SftpAlias); ok {
			u.SftpAlias = &alias
		} else {
			bad("sftp_alias")
		}
	}
	if v := u.CPUCapacityPercent; v != nil && (*v < 0 || *v > MaxCPUCapacityPercent) {
		bad("cpu_capacity_percent")
	}
	if v := u.CPUOverallocationPercent; v != nil && (*v < 0 || *v > MaxCPUOverallocationPercent) {
		bad("cpu_overallocation_percent")
	}
	if u.AdvertisedIPs != nil {
		ips, invalid := canonicalAdvertisedIPs(*u.AdvertisedIPs)
		u.AdvertisedIPs, fields = &ips, append(fields, invalid...)
	}
	if len(fields) > 0 {
		return u, problem.Validation(fields...)
	}
	return u, nil
}

// canonicalAlias accepts a host name (a trailing dot is allowed) or a bare
// IP literal without a zone. Digits and dots alone are no host name.
func canonicalAlias(alias string) (string, bool) {
	if len(alias) > maxSftpAliasBytes {
		return "", false
	}
	if a, err := netip.ParseAddr(alias); err == nil {
		return a.String(), a.Zone() == ""
	}
	return alias, strings.Trim(alias, "0123456789.") != "" && dnsName.MatchString(strings.TrimSuffix(alias, "."))
}

func (u NodeProfileUpdate) apply(p NodeProfile) NodeProfile {
	text := func(dst **string, v *string) {
		if v != nil {
			*dst = v
			if *v == "" {
				*dst = nil
			}
		}
	}
	text(&p.Description, u.Description)
	text(&p.SftpAlias, u.SftpAlias)
	if u.Public != nil {
		p.Public = *u.Public
	}
	if u.CPUCapacityPercent != nil {
		p.CPUCapacityPercent = *u.CPUCapacityPercent
	}
	if u.CPUOverallocationPercent != nil {
		p.CPUOverallocationPercent = *u.CPUOverallocationPercent
	}
	return p
}

func (p NodeProfile) changedFrom(old NodeProfile) []string {
	same := func(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }
	var changed []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"description", !same(p.Description, old.Description)},
		{"public", p.Public != old.Public},
		{"sftp_alias", !same(p.SftpAlias, old.SftpAlias)},
		{"cpu_capacity_percent", p.CPUCapacityPercent != old.CPUCapacityPercent},
		{"cpu_overallocation_percent", p.CPUOverallocationPercent != old.CPUOverallocationPercent},
	} {
		if f.changed {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// SetNodeProfileTx validates and stores the update under the caller's node
// lock and returns the names of the changed fields.
func (s *Service) SetNodeProfileTx(ctx context.Context, tx pgx.Tx, nodeID string, u NodeProfileUpdate) ([]string, error) {
	u, err := u.validate()
	if err != nil {
		return nil, err
	}
	node, err := s.GetNode(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	next := u.apply(node.Profile)
	changed := next.changedFrom(node.Profile)
	if len(changed) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET description = $2, public = $3, sftp_alias = $4,
cpu_capacity_percent = $5, cpu_overallocation_percent = $6 WHERE id = $1`,
			nodeID, next.Description, next.Public, next.SftpAlias, next.CPUCapacityPercent, next.CPUOverallocationPercent); err != nil {
			return nil, fmt.Errorf("infra: set node profile: %w", err)
		}
	}
	if u.AdvertisedIPs != nil {
		set, err := s.setAdvertisedIPsTx(ctx, tx, nodeID, *u.AdvertisedIPs)
		if err != nil {
			return nil, err
		}
		if set {
			changed = append(changed, AdvertisedIPsField)
		}
	}
	return changed, nil
}
