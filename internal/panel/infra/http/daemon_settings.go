package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// GetNodeDaemonSettings implements GET /api/application/nodes/{node_id}/daemon-settings.
func (h *Handlers) GetNodeDaemonSettings(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	v, err := h.resources.NodeDaemonSettings(r.Context(), nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, daemonSettingsJSON(v))
}

// UpdateNodeDaemonSettings implements PATCH /api/application/nodes/{node_id}/daemon-settings.
func (h *Handlers) UpdateNodeDaemonSettings(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err == nil {
		err = h.checkRootOnly(r, obj)
	}
	var update nodesettings.DaemonUpdate
	if err == nil {
		update, err = ParseDaemonSettings(obj)
	}
	var v nodesettings.DaemonView
	if err == nil {
		v, err = h.resources.UpdateNodeDaemonSettings(r.Context(), authz.SubjectFrom(r.Context()), nodeID, update)
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, daemonSettingsJSON(v))
}

// checkRootOnly refuses a root-only field, also one set to null or to a wrong
// value, unless a root admin's session in sudo mode sends it (SPEC-0017 D9.7,
// D10, D11): they decide whose client address and which web page a node trusts.
func (h *Handlers) checkRootOnly(r *http.Request, obj jsonbody.Object) error {
	rootOnly := false
	for name := range obj {
		rootOnly = rootOnly || daemonsettings.RootOnly(name)
	}
	if !rootOnly {
		return nil
	}
	return h.checkRootSession(r)
}

// checkRootSession admits only a root admin's session in sudo mode, for a field
// of an operation that is open to other admins and to application keys.
func (h *Handlers) checkRootSession(r *http.Request) error {
	if _, key := auth.APIKeyFrom(r.Context()); key {
		return auth.ErrRootSessionRequired
	}
	sess, ok := auth.SessionFrom(r.Context())
	if !ok {
		return auth.ErrRootSessionRequired
	}
	return auth.Admit(permissions.ClassAuthTrust, sess, h.svc.Now())
}

// ParseDaemonSettings reads a NodeDaemonSettingsUpdate strictly: at least one
// field, only known ones, each within its bounds or null for the node's own
// value.
func ParseDaemonSettings(obj jsonbody.Object) (nodesettings.DaemonUpdate, error) {
	var f jsonbody.Fields
	f.Only("", obj, daemonsettings.Fields()...)
	if len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed)
	}
	var u nodesettings.DaemonUpdate
	v := &u.Values
	for _, field := range []struct {
		name string
		read func(raw any) bool
	}{
		{daemonsettings.Listen, into(&v.Listen, asString)},
		{daemonsettings.SFTPListen, into(&v.SFTPListen, asString)},
		{daemonsettings.LogLevel, into(&v.LogLevel, asString)},
		{daemonsettings.LogMaxSizeMiB, into(&v.LogMaxSizeMiB, asInteger)},
		{daemonsettings.LogMaxFile, into(&v.LogMaxFile, asInteger)},
		{daemonsettings.InstallerMemoryMiB, into(&v.InstallerMemoryMiB, asInteger)},
		{daemonsettings.Timezone, into(&v.Timezone, asString)},
		{daemonsettings.CPUBurst, into(&v.CPUBurst, asBool)},
		{daemonsettings.DiskCheckIntervalSeconds, into(&v.DiskCheckIntervalSeconds, asInteger)},
		{daemonsettings.SearchSkip, into(&v.SearchSkip, asStrings)},
		{daemonsettings.PullTimeoutSeconds, into(&v.PullTimeoutSeconds, asInteger)},
		{daemonsettings.PullMaxBytes, into(&v.PullMaxBytes, asInteger)},
		{daemonsettings.TrustedProxies, into(&v.TrustedProxies, asStrings)},
		{daemonsettings.Edge, into(&v.Edge, asString)},
		{daemonsettings.ExtraOrigins, into(&v.ExtraOrigins, asStrings)},
	} {
		raw, present := obj[field.name]
		if !present {
			continue
		}
		u.Fields = append(u.Fields, field.name)
		if raw != nil && !field.read(raw) {
			f.Add("/"+field.name, apierrors.ValidationFailed)
		}
	}
	for _, name := range u.Values.Invalid() {
		f.Add("/"+name, apierrors.ValidationFailed)
	}
	return u, f.Err()
}

// into returns a reader that stores a value of the right type in dst.
func into[T any](dst **T, as func(any) (T, bool)) func(any) bool {
	return func(raw any) bool {
		v, ok := as(raw)
		if ok {
			*dst = &v
		}
		return ok
	}
}

func asString(raw any) (string, bool) { s, ok := raw.(string); return s, ok }

func asBool(raw any) (bool, bool) { b, ok := raw.(bool); return b, ok }

func asInteger(raw any) (int64, bool) {
	n, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return i, err == nil
}

func asStrings(raw any) ([]string, bool) {
	list, ok := raw.([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		s, isString := e.(string)
		ok = ok && isString
		out = append(out, s)
	}
	return out, ok
}

func daemonSettingsJSON(v nodesettings.DaemonView) openapi.NodeDaemonSettings {
	c := v.Configured
	out := openapi.NodeDaemonSettings{
		Configured: openapi.NodeDaemonSettingsValues{
			Listen: c.Listen, SftpListen: c.SFTPListen, LogLevel: (*openapi.NodeDaemonLogLevel)(c.LogLevel),
			LogMaxSizeMib: intPtr(c.LogMaxSizeMiB), LogMaxFile: intPtr(c.LogMaxFile), InstallerMemoryMib: intPtr(c.InstallerMemoryMiB),
			Timezone: c.Timezone, CpuBurst: c.CPUBurst, DiskCheckIntervalSeconds: intPtr(c.DiskCheckIntervalSeconds), SearchSkip: c.SearchSkip,
			PullTimeoutSeconds: intPtr(c.PullTimeoutSeconds), PullMaxBytes: c.PullMaxBytes,
			TrustedProxies: c.TrustedProxies, Edge: (*openapi.NodeDaemonEdge)(c.Edge), ExtraOrigins: c.ExtraOrigins,
		},
		Status:         openapi.NodeDaemonSettingsStatus(v.Status),
		RejectedFields: make([]openapi.RejectedNodeDaemonSetting, 0, len(v.Rejected)),
		OpenListeners:  make([]openapi.NodeDaemonOpenListener, 0, len(v.OpenListeners)),
	}
	for _, f := range v.Rejected {
		out.RejectedFields = append(out.RejectedFields, openapi.RejectedNodeDaemonSetting{Field: f.Field, Code: f.Code})
	}
	for _, l := range v.OpenListeners {
		out.OpenListeners = append(out.OpenListeners, openapi.NodeDaemonOpenListener{
			Field: openapi.NodeDaemonOpenListenerField(l.Field), Address: l.Address, ClosesAt: l.ClosesAt.UTC()})
	}
	if v.Effective != nil {
		rows := make([]openapi.NodeDaemonSettingRow, 0, len(v.Effective))
		for _, r := range v.Effective {
			rows = append(rows, daemonRowJSON(r, v.Locked))
		}
		out.Effective = &rows
	}
	return out
}

// flagsWithoutKey are the local flags of halvod that its env file cannot set.
var flagsWithoutKey = []string{"env_file", "force", "json", "probe", "quick", "purge", "token", "fingerprint"}

// daemonRowJSON adds to a value in force who can change it and where.
func daemonRowJSON(r nodesettings.DaemonRow, locked []string) openapi.NodeDaemonSettingRow {
	out := openapi.NodeDaemonSettingRow{Name: r.Name, Value: r.Value, Source: openapi.NodeDaemonSettingRowSource(r.Source),
		Scope: openapi.NodeDaemonScopePanel, Locked: slices.Contains(locked, r.Name)}
	flag := ""
	switch {
	case daemonsettings.IsField(r.Name):
		flag = daemonsettings.Flag(r.Name)
		if daemonsettings.RootOnly(r.Name) {
			out.Scope = openapi.NodeDaemonScopeRoot
		}
	case !nodesettings.IsNodeSetting(r.Name):
		out.Scope, out.Locked = openapi.NodeDaemonScopeLocal, true
		if !slices.Contains(flagsWithoutKey, r.Name) {
			flag = r.Name
		}
	}
	if flag != "" {
		key := "HALVOD_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
		out.EnvKey = &key
	}
	return out
}
