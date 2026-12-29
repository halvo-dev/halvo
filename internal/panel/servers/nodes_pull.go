package servers

import (
	"slices"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
)

// UnappliedPullSettings are the stored pull settings that the node does not
// apply, for the list of UnappliedNodeSettings. They can only be stored for a
// node that applied them before: it was rolled back, or lost the capability.
func (s *Service) UnappliedPullSettings(node infra.Node, settings nodesettings.Pull) []openapi.UnappliedNodeSetting {
	unsupported, _ := s.Infra.UnsupportedNodeSettings(node)
	var fields []openapi.UnappliedNodeSetting
	for _, field := range settings.Overrides() {
		reason := openapi.UnappliedFeatureUnavailable
		if !node.SupportsPullSettings() {
			reason = openapi.UnappliedNodeOutdated
		} else if !slices.Contains(unsupported, field) {
			continue
		}
		fields = append(fields, openapi.UnappliedNodeSetting{Field: openapi.UnappliedNodeSettingField(field), Reason: reason})
	}
	return fields
}
