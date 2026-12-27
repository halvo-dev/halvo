package http

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	servershttp "github.com/halvo/halvo/internal/panel/servers/http"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Node allocations (SPEC-0005 § Behavior 1, admin.nodes.manage). The
// servers module implements them: desired holders, holds and the
// Idempotency-Key rows are server data (as the SPEC-0004 node view).

// allocationJSON renders an Allocation of the admin list.
func allocationJSON(v servers.NodeAllocationView) openapi.Allocation {
	out := openapi.Allocation{Id: v.ID, NodeId: v.NodeID, Ip: v.IP, Port: int(v.Port), Alias: v.Alias,
		ServerId: v.ServerID, ServerName: v.ServerName, Notes: v.Notes, Primary: v.Primary, Kind: servershttp.AllocationKindJSON(v.Kind),
		ShowPort: &v.ShowPort, IsLocked: &v.Locked}
	if v.Hold != nil {
		id := v.Hold.ServerID
		out.HeldByServerId = &id
	}
	return out
}

// allocationCursor is the opaque keyset cursor of the node allocation list:
// the (ip, port) of the last item.
func allocationCursor(v servers.NodeAllocationView) *string {
	c := base64.RawURLEncoding.EncodeToString([]byte(v.IP + "|" + strconv.Itoa(int(v.Port))))
	return &c
}

func parseAllocationCursor(c string) (ip string, port int32, ok bool) {
	if c == "" || len(c) > page.MaxCursorBytes {
		return "", 0, false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(c)
	if err != nil {
		return "", 0, false
	}
	ipText, portText, found := strings.Cut(string(b), "|")
	p, perr := strconv.Atoi(portText)
	canon, valid := servers.CanonicalIP(ipText)
	if !found || perr != nil || !valid || canon != ipText || p < infra.MinAllocationPort || p > infra.MaxAllocationPort {
		return "", 0, false
	}
	return ipText, int32(p), true //nolint:gosec // range-checked
}

// ListNodeAllocations implements GET /api/application/nodes/{node_id}/allocations.
func (h *Handlers) ListNodeAllocations(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID, params openapi.ListNodeAllocationsParams) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	f := infra.AllocationFilter{Limit: 100}
	var fields []problem.FieldError
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > infra.MaxAllocationPage {
			fields = append(fields, problem.Field("/limit", apierrors.ValidationFailed))
		}
		f.Limit = *params.Limit
	}
	if params.Ip != nil {
		ip, ok := servers.CanonicalIP(*params.Ip)
		if !ok {
			fields = append(fields, problem.Field("/ip", apierrors.ValidationFailed))
		}
		f.IP = &ip
	}
	if params.Port != nil {
		if *params.Port < infra.MinAllocationPort || *params.Port > infra.MaxAllocationPort {
			fields = append(fields, problem.Field("/port", apierrors.ValidationFailed))
		}
		p := int32(*params.Port) //nolint:gosec // range-checked
		f.Port = &p
	}
	f.Assigned = params.Assigned
	if params.Cursor != nil {
		ip, port, ok := parseAllocationCursor(*params.Cursor)
		if !ok {
			fields = append(fields, problem.Field("/cursor", apierrors.ValidationFailed))
		}
		f.AfterIP, f.AfterPort = &ip, port
	}
	if len(fields) > 0 {
		problem.Write(w, r, h.logger, problem.Validation(fields...))
		return
	}
	limit := f.Limit
	f.Limit++
	list, err := h.resources.ListNodeAllocations(r.Context(), authz.SubjectFrom(r.Context()), nodeID, f)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AllocationList{Data: []openapi.Allocation{}}
	if len(list) > limit {
		list = list[:limit]
		out.NextCursor = allocationCursor(list[len(list)-1])
	}
	for _, v := range list {
		out.Data = append(out.Data, allocationJSON(v))
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ParseAllocationCreate reads an AllocationCreateRequest strictly.
func ParseAllocationCreate(obj jsonbody.Object) (servers.NodeAllocationInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "ip", "ports", "alias")
	var in servers.NodeAllocationInput
	if ip, ok := f.String("", obj, "ip", true); ok {
		if len(ip) < 1 || len(ip) > 253 {
			f.Add("/ip", apierrors.ValidationFailed)
		}
		in.IP = ip
	}
	if v, present := obj["ports"]; !present {
		f.Add("/ports", apierrors.ValidationFailed)
	} else if list, ok := v.([]any); !ok || len(list) < 1 || len(list) > infra.MaxAllocationPorts {
		f.Add("/ports", apierrors.ValidationFailed)
	} else {
		for i, e := range list {
			s, ok := e.(string)
			if !ok {
				f.Add("/ports/"+strconv.Itoa(i), apierrors.ValidationFailed)
				continue
			}
			in.Ports = append(in.Ports, s)
		}
	}
	in.Alias = nullableText(&f, obj, "alias", infra.MaxAliasRunes)
	return in, f.Err()
}

// nullableText reads a required, nullable text member (alias).
func nullableText(f *jsonbody.Fields, obj jsonbody.Object, name string, n int) *string {
	v, present := obj[name]
	if !present {
		f.Add("/"+name, apierrors.ValidationFailed)
		return nil
	}
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok || !infra.ValidText(s, n) {
		f.Add("/"+name, apierrors.ValidationFailed)
		return nil
	}
	return &s
}

// optionalBool reads an optional boolean member; null is no boolean.
func optionalBool(f *jsonbody.Fields, obj jsonbody.Object, name string) *bool {
	v, present := obj[name]
	if !present {
		return nil
	}
	b, ok := v.(bool)
	if !ok {
		f.Add("/"+name, apierrors.ValidationFailed)
		return nil
	}
	return &b
}

func validIdempotencyKey(k string) bool {
	if len(k) < 1 || len(k) > 128 {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// CreateNodeAllocations implements POST /api/application/nodes/{node_id}/allocations.
func (h *Handlers) CreateNodeAllocations(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID, params openapi.CreateNodeAllocationsParams) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseAllocationCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.resources.CreateNodeAllocations(r.Context(), authz.SubjectFrom(r.Context()), nodeID, in, params.IdempotencyKey)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(append(res.Body, '\n'))
}

// UpdateNodeAllocation implements PATCH /api/application/nodes/{node_id}/allocations/{allocation_id}.
func (h *Handlers) UpdateNodeAllocation(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID, allocationID openapi.AllocationID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "alias", "show_port", "is_locked")
	in := servers.NodeAllocationUpdate{Alias: nullableText(&f, obj, "alias", infra.MaxAliasRunes),
		ShowPort: optionalBool(&f, obj, "show_port"), Locked: optionalBool(&f, obj, "is_locked")}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	v, err := h.resources.UpdateNodeAllocation(r.Context(), authz.SubjectFrom(r.Context()), nodeID, allocationID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, allocationJSON(v))
}

// BulkUpdateNodeAllocationIP implements PATCH /api/application/nodes/{node_id}/allocations/ip.
func (h *Handlers) BulkUpdateNodeAllocationIP(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "old_ip", "new_ip")
	oldIP, hasOld := f.String("", obj, "old_ip", true)
	if canon, ok := servers.CanonicalIP(oldIP); hasOld && (!ok || canon != oldIP) {
		f.Add("/old_ip", apierrors.ValidationFailed)
	}
	newIP, hasNew := f.String("", obj, "new_ip", true)
	if addr, ok := infra.ParseAllocationIP(newIP); hasNew && (!ok || addr.String() != newIP || newIP == oldIP) {
		f.Add("/new_ip", apierrors.ValidationFailed)
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	n, err := h.resources.MoveNodeAllocations(r.Context(), authz.SubjectFrom(r.Context()), nodeID, oldIP, newIP)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.AllocationBulkIPUpdateResult{Updated: n})
}

// DeleteNodeAllocation implements DELETE /api/application/nodes/{node_id}/allocations/{allocation_id}.
func (h *Handlers) DeleteNodeAllocation(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID, allocationID openapi.AllocationID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	if !ids.Valid(ids.Alloc, allocationID) {
		problem.Write(w, r, h.logger, problem.New(apierrors.NotFound, "The allocation does not exist."))
		return
	}
	if _, err := h.resources.DeleteNodeAllocations(r.Context(), authz.SubjectFrom(r.Context()), nodeID, []string{allocationID}, nil, true); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// BulkDeleteNodeAllocations implements POST /api/application/nodes/{node_id}/allocations/delete.
func (h *Handlers) BulkDeleteNodeAllocations(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "ids", "ip")
	var list []string
	var ip *string
	idsV, hasIDs := obj["ids"]
	ipV, hasIP := obj["ip"]
	if !hasIDs {
		f.Add("/ids", apierrors.ValidationFailed)
	}
	if !hasIP {
		f.Add("/ip", apierrors.ValidationFailed)
	}
	if idsV != nil {
		arr, ok := idsV.([]any)
		if !ok || len(arr) > 1000 {
			f.Add("/ids", apierrors.ValidationFailed)
		}
		for i, e := range arr {
			s, ok := e.(string)
			if !ok || !ids.Valid(ids.Alloc, s) {
				f.Add("/ids/"+strconv.Itoa(i), apierrors.ValidationFailed)
				continue
			}
			list = append(list, s)
		}
	}
	if ipV != nil {
		s, ok := ipV.(string)
		canon, valid := servers.CanonicalIP(s)
		if !ok || !valid || canon != s {
			f.Add("/ip", apierrors.ValidationFailed)
		}
		ip = &s
	}
	if hasIDs && hasIP && (idsV == nil) == (ipV == nil) {
		f.Add("", apierrors.ValidationFailed) // exactly one of ids and ip
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	n, err := h.resources.DeleteNodeAllocations(r.Context(), authz.SubjectFrom(r.Context()), nodeID, list, ip, false)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.AllocationBulkDeleteResult{Deleted: n})
}
