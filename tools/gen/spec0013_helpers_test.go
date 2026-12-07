package main

import (
	"encoding/json"
	"slices"

	apierrors "github.com/halvo/halvo/gen/errors"
)

// spec0013Manifest is every SPEC-0013 operation of TASK-0120
// (testdata/spec0013-operations.json), in the spec0011Operation shape: route,
// access class, owner task, transfer annotation, permission, every error code
// (the implicit maintenance included), success status and JSON body schemas.
var spec0013Manifest = func() []spec0011Operation {
	text, err := readRepositoryFile("tools/gen/testdata/spec0013-operations.json")
	if err != nil {
		panic(err)
	}
	var entries []spec0011Operation
	if err := json.Unmarshal([]byte(text), &entries); err != nil {
		panic(err)
	}
	return entries
}()

// spec0013ErrorStatuses are the new codes of SPEC-0013 § Contract delta (D3,
// D6, D28).
var spec0013ErrorStatuses = map[apierrors.Code]int{
	"macvlan_unavailable": 409, "network_guard_failed": 503, "force_outgoing_ip_macvlan": 422,
}

// spec0013AddedErrors are the codes SPEC-0013 adds to earlier operations
// (D1, D3, D25(19), D28): the macvlan pool on the node settings, the network
// mode switch, the macvlan allocation rules and the transfer target rule.
var spec0013AddedErrors = map[string][]apierrors.Code{
	"updateNodeSettings":       {"allocation_conflict", "allocation_in_use"},
	"updateAdminServerStartup": {"allocation_unavailable", "auto_allocation_unavailable", "force_outgoing_ip_macvlan", "macvlan_unavailable"},
	"updateServerAllocations":  {"allocation_in_use", "force_outgoing_ip_macvlan"},
	"startServerTransfer":      {"allocation_unavailable", "macvlan_unavailable"},
	"createTransferBatch":      {"allocation_unavailable", "macvlan_unavailable"},
	// D31(1): the node allocation operations refuse macvlan allocations.
	"updateNodeAllocation": {"allocation_in_use"},
	// D32(3): no allocation creation for a server in macvlan mode.
	"createServerAllocation": {"allocation_in_use"},
}

// withSpec0013Errors adds the SPEC-0013 codes to the frozen error list of an
// earlier operation; withSpec0012Errors calls it, so every historical test
// that extends its frozen list sees the SPEC-0013 additions (and, through
// withSpec0014Errors, the SPEC-0014 ones).
func withSpec0013Errors(id string, frozen []apierrors.Code) []apierrors.Code {
	frozen = withSpec0014Errors(id, frozen)
	added, ok := spec0013AddedErrors[id]
	if !ok {
		return frozen
	}
	codes := append(slices.Clone(frozen), added...)
	slices.Sort(codes)
	return slices.Compact(codes)
}

// spec0013NotRecorded are the write operations SPEC-0013 adds to not_recorded
// (D30(1)): reading notifications and dismissing a banner.
var spec0013NotRecorded = []string{"dismissBanner", "markAllNotificationsRead", "markNotificationsRead"}

// spec0013AddedProperties are the optional properties SPEC-0013 adds to
// earlier schemas (D1, D3, D10, D28).
var spec0013AddedProperties = map[string][]string{
	"NodeSettings":        {"macvlan"},
	"NodeSettingsUpdate":  {"macvlan"},
	"AdminStartupUpdate":  {"network_mode"},
	"StartupUpdateResult": {"network_mode"},
	"AdminServer":         {"network_mode"},
	"Server":              {"network_mode"},
	"Allocation":          {"kind"},
	"ServerAllocation":    {"kind"},
}

// withoutSpec0013Properties drops the SPEC-0013 additions from a schema's
// property list, so the earlier exact-property tests keep pinning the rest.
func withoutSpec0013Properties(schema string, properties []string) []string {
	added := spec0013AddedProperties[schema]
	return slices.DeleteFunc(slices.Clone(properties), func(p string) bool { return slices.Contains(added, p) })
}

// spec0013BoundedMaps are the new open objects of SPEC-0013: string maps
// bounded by maxProperties, a propertyNames pattern and a value maxLength
// (D30(3)); every other new object is closed.
var spec0013BoundedMaps = map[string]bool{"NotificationParams": true}
