package http

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Server allocations (SPEC-0005 § Behavior 2, D5, D8, D9, D53). Every
// operation checks its permission in the service before any member of the
// body is used (S-01).

// AllocationJSON renders a ServerAllocation.
func AllocationJSON(v servers.AllocationView) openapi.ServerAllocation {
	return openapi.ServerAllocation{Id: v.ID, Ip: v.IP, Port: int(v.Port), Alias: v.Alias, Notes: v.Notes, Primary: v.Primary, Running: v.Running,
		Kind: allocationKind(v.Kind), ShowPort: &v.ShowPort, IsLocked: &v.Locked}
}

// AllocationRefJSON renders an AllocationRef.
func AllocationRefJSON(v servers.AllocationView) *openapi.AllocationRef {
	return &openapi.AllocationRef{Id: v.ID, Ip: v.IP, Port: int(v.Port), Alias: v.Alias, ShowPort: &v.ShowPort, IsLocked: &v.Locked}
}

func allocationsJSON(vs []servers.AllocationView) []openapi.ServerAllocation {
	out := make([]openapi.ServerAllocation, 0, len(vs))
	for _, v := range vs {
		out = append(out, AllocationJSON(v))
	}
	return out
}

// allocIDs reads an array member of allocation IDs (at most max, each a
// well-formed ID); field errors point at the member or the element.
func allocIDs(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, maxN int) []string {
	ptr := jsonbody.Pointer(prefix, name)
	v, present := obj[name]
	if !present {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	list, ok := v.([]any)
	if !ok || len(list) > maxN {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	out := make([]string, 0, len(list))
	for i, e := range list {
		id, ok := e.(string)
		if !ok || !ids.Valid(ids.Alloc, id) {
			f.Add(ptr+"/"+strconv.Itoa(i), apierrors.ValidationFailed)
			continue
		}
		out = append(out, id)
	}
	return out
}

// nullableText reads a required, nullable string member of at most n
// characters without control characters (alias, notes).
func nullableText(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, n int) *string {
	ptr := jsonbody.Pointer(prefix, name)
	v, present := obj[name]
	if !present {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok || !infra.ValidText(s, n) {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	return &s
}

// nullablePort reads a required, nullable Port member.
func nullablePort(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *int32 {
	v, present := obj[name]
	if present && v == nil {
		return nil
	}
	p, ok := f.Int(prefix, obj, name, infra.MinAllocationPort, infra.MaxAllocationPort)
	if !ok {
		return nil
	}
	port := int32(p) //nolint:gosec // range-checked
	return &port
}

// nullableIP reads a required, nullable IPAddress member (a canonical
// literal of D2).
func nullableIP(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) *string {
	ptr := jsonbody.Pointer(prefix, name)
	v, present := obj[name]
	if !present {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	if v == nil {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	a, allowed := infra.ParseAllocationIP(s)
	if !allowed || a.String() != s {
		f.Add(ptr, apierrors.ValidationFailed)
		return nil
	}
	return &s
}

// parseSelection reads ServerCreateRequest.allocations (D5).
func parseSelection(f *jsonbody.Fields, obj jsonbody.Object) *servers.AllocationSelection {
	sel, ok := f.Object("", obj, "allocations")
	if !ok {
		return nil
	}
	if _, auto := sel["auto"]; auto {
		f.Only("/allocations", sel, "auto")
		a, ok := f.Object("/allocations", sel, "auto")
		if !ok {
			return nil
		}
		const p = "/allocations/auto"
		f.Only(p, a, "ip", "port_start", "port_end", "dedicated_ip", "count")
		out := servers.AutoSelection{IP: nullableIP(f, p, a, "ip"), PortStart: nullablePort(f, p, a, "port_start"),
			PortEnd: nullablePort(f, p, a, "port_end"), Dedicated: boolMember(f, p, a, "dedicated_ip"), Count: 1}
		if _, present := a["count"]; present {
			if n, ok := f.Int(p, a, "count", 1, 20); ok {
				out.Count = int(n)
			}
		}
		if out.PortStart != nil && out.PortEnd != nil && *out.PortStart > *out.PortEnd {
			f.Add(p+"/port_end", apierrors.ValidationFailed)
		}
		return &servers.AllocationSelection{Auto: &out}
	}
	f.Only("/allocations", sel, "primary_id", "additional_ids")
	out := servers.AllocationSelection{}
	if id, ok := f.String("/allocations", sel, "primary_id", true); ok {
		if !ids.Valid(ids.Alloc, id) {
			f.Add("/allocations/primary_id", apierrors.ValidationFailed)
		}
		out.PrimaryID = id
	}
	out.AdditionalIDs = allocIDs(f, "/allocations", sel, "additional_ids", infra.MaxAllocationsPerServer-1)
	seen := map[string]bool{out.PrimaryID: true}
	for i, id := range out.AdditionalIDs {
		if seen[id] {
			f.Add("/allocations/additional_ids/"+strconv.Itoa(i), apierrors.ValidationFailed)
		}
		seen[id] = true
	}
	return &out
}

// parseCreateNetwork reads the SPEC-0005 members of ServerCreateRequest.
func parseCreateNetwork(f *jsonbody.Fields, obj jsonbody.Object, in *servers.CreateInput) {
	if _, present := obj["allocations"]; present {
		in.Allocations = parseSelection(f, obj)
	}
	if v, present := obj["allocation_limit"]; present && v != nil {
		if n, ok := f.Int("", obj, "allocation_limit", 0, infra.MaxAllocationsPerServer); ok {
			l := int32(n) //nolint:gosec // range-checked
			in.AllocationLimit = &l
		}
	}
	if _, present := obj["force_outgoing_ip"]; present {
		in.ForceOutgoingIP = boolMember(f, "", obj, "force_outgoing_ip")
	}
	if in.ForceOutgoingIP && in.Allocations == nil {
		f.Add("/force_outgoing_ip", apierrors.ValidationFailed) // D10: needs a primary
	}
}

// ParseServerAllocationsUpdate reads a ServerAllocationsUpdate strictly.
func ParseServerAllocationsUpdate(obj jsonbody.Object) (servers.BuildInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "expected_generation", "add_ids", "remove_ids", "primary_id", "allocation_limit", "force_outgoing_ip")
	var in servers.BuildInput
	if g, ok := f.Int("", obj, "expected_generation", 1, 1<<62); ok {
		in.ExpectedGeneration = g
	}
	in.AddIDs = allocIDs(&f, "", obj, "add_ids", infra.MaxAllocationsPerServer)
	in.RemoveIDs = allocIDs(&f, "", obj, "remove_ids", infra.MaxAllocationsPerServer)
	if v, present := obj["primary_id"]; present {
		in.PrimarySet = true
		if v != nil {
			id, ok := v.(string)
			if !ok || !ids.Valid(ids.Alloc, id) {
				f.Add("/primary_id", apierrors.ValidationFailed)
			} else {
				in.PrimaryID = &id
			}
		}
	}
	if v, present := obj["allocation_limit"]; present {
		in.LimitSet = true
		if v != nil {
			if n, ok := f.Int("", obj, "allocation_limit", 0, infra.MaxAllocationsPerServer); ok {
				l := int32(n) //nolint:gosec // range-checked
				in.Limit = &l
			}
		}
	}
	if _, present := obj["force_outgoing_ip"]; present {
		b := boolMember(&f, "", obj, "force_outgoing_ip")
		in.Force = &b
	}
	return in, f.Err()
}

// UpdateServerAllocations implements PATCH /api/application/servers/{server_id}/allocations
// (admin.servers.allocations).
func (h *Handlers) UpdateServerAllocations(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	subj := authz.SubjectFrom(r.Context())
	if !h.adminFirst(w, r, permissions.AdminServersAllocations) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseServerAllocationsUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.UpdateAllocations(r.Context(), subj, serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.ServerAllocationsResult{Generation: int(res.Generation), Allocations: allocationsJSON(res.Allocations),
		ForceOutgoingIp: res.Force}
	if res.Limit != nil {
		l := int(*res.Limit)
		out.AllocationLimit = &l
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ListServerAllocations implements GET /api/client/servers/{server_id}/allocations.
func (h *Handlers) ListServerAllocations(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	list, err := h.svc.ListAllocations(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.ServerAllocationList{Data: allocationsJSON(list)})
}

// CreateServerAllocation implements POST /api/client/servers/{server_id}/allocations
// (empty body, D8).
func (h *Handlers) CreateServerAllocation(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.CreateServerAllocationParams) {
	if params.IdempotencyKey != nil && !validIdempotencyKey(*params.IdempotencyKey) {
		problem.Write(w, r, h.logger, problem.Validation(problem.Field("/Idempotency-Key", apierrors.ValidationFailed)))
		return
	}
	res, err := h.svc.AddAllocation(r.Context(), authz.SubjectFrom(r.Context()), serverID, params.IdempotencyKey,
		func(v servers.AllocationView) ([]byte, error) { return json.Marshal(AllocationJSON(v)) })
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeCreated(w, res.Body)
}

// forbidden maps an authz denial to 403 (anything else fails closed).
func forbidden(err error) error {
	if errors.Is(err, authz.ErrDenied) {
		return problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	return err
}

func writeCreated(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(append(body, '\n'))
}

// UpdateServerAllocation implements PATCH /api/client/servers/{server_id}/allocations/{allocation_id}.
func (h *Handlers) UpdateServerAllocation(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, allocationID openapi.AllocationID) {
	if !h.clientFirst(w, r, serverID, permissions.ServerAllocationsUpdate) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "notes")
	notes := nullableText(&f, "", obj, "notes", infra.MaxNotesRunes)
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	v, err := h.svc.UpdateAllocationNotes(r.Context(), authz.SubjectFrom(r.Context()), serverID, allocationID, notes)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, AllocationJSON(v))
}

// SetPrimaryServerAllocation implements POST /api/client/servers/{server_id}/allocations/{allocation_id}/primary.
func (h *Handlers) SetPrimaryServerAllocation(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, allocationID openapi.AllocationID) {
	v, err := h.svc.SetPrimary(r.Context(), authz.SubjectFrom(r.Context()), serverID, allocationID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, AllocationJSON(v))
}

// DeleteServerAllocation implements DELETE /api/client/servers/{server_id}/allocations/{allocation_id}.
func (h *Handlers) DeleteServerAllocation(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, allocationID openapi.AllocationID) {
	if err := h.svc.RemoveAllocation(r.Context(), authz.SubjectFrom(r.Context()), serverID, allocationID); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
