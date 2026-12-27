package servers

import (
	"context"
	"slices"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// unsupportedBackupExports is what the node cannot apply of the export
// settings: everything when it builds no exports, else what it reported.
func (s *Service) unsupportedBackupExports(ctx context.Context, q db.DBTX, node infra.Node) ([]string, error) {
	exports, err := infra.SupportsBackupExports(ctx, q, node.ID)
	if err != nil {
		return nil, err
	}
	reported, _ := s.Infra.UnsupportedNodeSettings(node)
	return nodesettings.UnsupportedBackupExports(reported, exports), nil
}

// UnappliedBackupExports are the stored export settings that the node does not
// apply, for the list of UnappliedNodeSettings. They can only be stored for a
// node that applied them before: it was rolled back, or lost the capability.
func (s *Service) UnappliedBackupExports(ctx context.Context, node infra.Node, settings nodesettings.BackupExports) ([]openapi.UnappliedNodeSetting, error) {
	overrides := settings.Overrides()
	if len(overrides) == 0 {
		return nil, nil
	}
	unsupported, err := s.unsupportedBackupExports(ctx, s.Pool, node)
	if err != nil {
		return nil, err
	}
	var fields []openapi.UnappliedNodeSetting
	for _, field := range overrides {
		if !slices.Contains(unsupported, field) {
			continue
		}
		reason := openapi.UnappliedFeatureUnavailable
		if !node.KnowsBackupExports() {
			reason = openapi.UnappliedNodeOutdated
		}
		fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(field), Reason: reason})
	}
	return fields, nil
}
