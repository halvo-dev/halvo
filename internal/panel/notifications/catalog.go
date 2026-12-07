package notifications

import "slices"

// KindParams are the params each NotificationKind may carry (SPEC-0013
// D30(3)): the placeholders its catalog text can use. It is the source of
// tools/i18ncheck's placeholder check (TASK-0124); InsertTx refuses any
// other key, so a producer and the catalog cannot drift apart.
var KindParams = map[Kind][]string{
	BackupFailed:         {"server_name", "backup_name", "error_type"},
	RestoreFinished:      {"server_name", "backup_name", "outcome", "error_type"},
	TransferFinished:     {"server_name"},
	TransferFailed:       {"server_name", "error_code"},
	ServerInstallFailed:  {"server_name", "exit_code"},
	UpdateAvailable:      {"version"},
	NodeOutdated:         {"node_name", "version"},
	NodeOffline:          {"node_name"},
	RecoveryWordsMissing: {},
	// SPEC-0012 D54: advisories lists the matched IDs, comma-separated.
	NodeRuntimeVulnerable: {"node_name", "advisories"},
}

// SystemBannerParams are the params of each SystemBannerKind:
// node_guard_failed names one node or, aggregated, the node count.
var SystemBannerParams = map[string][]string{
	SystemMaintenance:        {},
	SystemUpdateInProgress:   {},
	SystemReleaseKeysMissing: {},
	SystemUpdateIndexExpired: {},
	SystemNodeGuardFailed:    {"node_name", "node_count"},
	SystemMailDeliveryPaused: {},
	// SPEC-0012 D54: one banner, naming the node or, for several, the count.
	SystemNodeRuntimeVulnerable: {"node_name", "node_count"},
}

// knownParams reports whether every key of params is listed in allowed.
func knownParams(allowed []string, params map[string]string) bool {
	for k := range params {
		if !slices.Contains(allowed, k) {
			return false
		}
	}
	return true
}
