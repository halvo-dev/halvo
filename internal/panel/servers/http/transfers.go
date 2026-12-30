package http

import (
	"encoding/json"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Server transfers (SPEC-0011 D1, D2, D9, D12, D24, D35(8), D47(6);
// TASK-0105).

// TransferJSON renders a transfer.
func TransferJSON(t servers.Transfer) openapi.Transfer {
	out := openapi.Transfer{
		Id: t.ID, ServerId: t.ServerID, SourceNodeId: t.SourceNodeID, TargetNodeId: t.TargetNodeID, BatchId: t.BatchID,
		State: openapi.TransferState(t.State), Attempt: int(t.Attempt), ErrorCode: t.ErrorCode, BytesDone: t.BytesDone,
		BytesTotal: t.BytesTotal, SkippedSpecialFiles: t.SkippedSpecial, SkippedSymlinks: t.SkippedSymlinks,
		TakeNodeLocalRepository: t.TakeRepository, StartOnCompletion: t.StartOnCompletion, RequestedBy: t.RequestedBy,
		CreatedAt: t.CreatedAt.UTC(),
	}
	if t.TakeBackupIDs != nil {
		out.TakeBackupIds = &t.TakeBackupIDs
	}
	if t.Phase != nil {
		p := openapi.TransferPhase(*t.Phase)
		out.Phase = &p
	}
	if t.StartedAt != nil {
		v := t.StartedAt.UTC()
		out.StartedAt = &v
	}
	if t.FinishedAt != nil {
		v := t.FinishedAt.UTC()
		out.FinishedAt = &v
	}
	return out
}

// BatchJSON renders a batch: every transfer counts in the summary, an entry
// is listed only when visible to the caller (D47(6)).
func BatchJSON(b servers.Batch, visible func(servers.Transfer) bool) openapi.TransferBatch {
	out := openapi.TransferBatch{Id: b.ID, TargetNodeId: b.TargetNodeID, RequestedBy: b.RequestedBy, CreatedAt: b.CreatedAt.UTC(),
		Transfers: []openapi.TransferBatchEntry{}}
	for _, t := range b.Transfers {
		out.Summary.Total++
		switch t.State {
		case servers.TransferPending:
			out.Summary.Pending++
		case servers.TransferDone:
			out.Summary.Done++
		case servers.TransferFailed:
			out.Summary.Failed++
		case servers.TransferCanceled:
			out.Summary.Canceled++
		case servers.TransferReverted:
			out.Summary.Reverted++
		default:
			out.Summary.Active++
		}
		if visible(t) {
			out.Transfers = append(out.Transfers, openapi.TransferBatchEntry{TransferId: t.ID, ServerId: t.ServerID,
				State: openapi.TransferState(t.State), ErrorCode: t.ErrorCode})
		}
	}
	return out
}

func writeAccepted(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(append(body, '\n'))
}

// parseTransferCreate reads a TransferCreate strictly (S-01, E1).
func parseTransferCreate(obj jsonbody.Object) (servers.TransferInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "target_node_id", "allocations", "take_node_local_repository", "take_backup_ids", "start_on_completion")
	var in servers.TransferInput
	if id, ok := f.String("", obj, "target_node_id", true); ok {
		if !ids.Valid(ids.Node, id) {
			f.Add("/target_node_id", apierrors.ValidationFailed)
		}
		in.TargetNodeID = id
	}
	if _, present := obj["allocations"]; !present {
		f.Add("/allocations", apierrors.ValidationFailed)
	} else if sel := parseSelection(&f, obj); sel != nil {
		in.Allocations = *sel
		// D2: without a count, as many allocations as the server has.
		if sel.Auto != nil {
			if a, ok := obj["allocations"].(jsonbody.Object)["auto"].(jsonbody.Object); ok {
				if _, counted := a["count"]; !counted {
					in.Allocations.Auto.Count = 0
				}
			}
		}
	}
	if _, present := obj["take_node_local_repository"]; present {
		in.TakeRepository = boolMember(&f, "", obj, "take_node_local_repository")
	}
	if _, present := obj["start_on_completion"]; present {
		in.StartOnCompletion = boolMember(&f, "", obj, "start_on_completion")
	}
	parseSelectedBackups(&f, obj, &in)
	return in, f.Err()
}

// parseSelectedBackups reads take_backup_ids (D51): with it the node-local
// repository is taken, so an explicit false contradicts it.
func parseSelectedBackups(f *jsonbody.Fields, obj jsonbody.Object, in *servers.TransferInput) {
	const field = "/take_backup_ids"
	if _, present := obj["take_backup_ids"]; !present {
		return
	}
	if _, present := obj["take_node_local_repository"]; present && !in.TakeRepository {
		f.Add(field, apierrors.ValidationFailed)
	}
	in.TakeRepository = true
	in.TakeBackupIDs = allocIDsOf(f, obj, "take_backup_ids", ids.Backup, servers.MaxSelectedBackups)
	if in.TakeBackupIDs == nil {
		return // not an array, or too long
	}
	list, _ := obj["take_backup_ids"].([]any)
	seen := make(map[string]bool, len(list))
	for i, v := range list {
		id, ok := v.(string)
		if ok && seen[id] {
			f.Add(jsonbody.Pointer(field, itoa(i)), apierrors.ValidationFailed)
		}
		seen[id] = true
	}
}

// parseBatchCreate reads a TransferBatchCreate strictly.
func parseBatchCreate(obj jsonbody.Object) (servers.BatchInput, error) {
	var f jsonbody.Fields
	f.Only("", obj, "server_ids", "target_node_id", "allocation_strategy", "take_node_local_repository", "start_on_completion")
	var in servers.BatchInput
	if id, ok := f.String("", obj, "target_node_id", true); ok {
		if !ids.Valid(ids.Node, id) {
			f.Add("/target_node_id", apierrors.ValidationFailed)
		}
		in.TargetNodeID = id
	}
	in.ServerIDs = allocIDsOf(&f, obj, "server_ids", ids.Server, servers.MaxBatchServers)
	if len(in.ServerIDs) == 0 {
		f.Add("/server_ids", apierrors.ValidationFailed)
	}
	if strategy, ok := f.Object("", obj, "allocation_strategy"); ok {
		f.Only("/allocation_strategy", strategy, "auto")
		sel := parseSelection(&f, jsonbody.Object{"allocations": strategy})
		if sel == nil || sel.Auto == nil {
			f.Add("/allocation_strategy/auto", apierrors.ValidationFailed)
		} else {
			in.Auto = *sel.Auto
		}
	} else {
		f.Add("/allocation_strategy", apierrors.ValidationFailed)
	}
	if _, present := obj["take_node_local_repository"]; present {
		in.TakeRepository = boolMember(&f, "", obj, "take_node_local_repository")
	}
	if _, present := obj["start_on_completion"]; present {
		in.StartOnCompletion = boolMember(&f, "", obj, "start_on_completion")
	}
	return in, f.Err()
}

// allocIDsOf reads a bounded array of IDs with prefix.
func allocIDsOf(f *jsonbody.Fields, obj jsonbody.Object, name string, prefix ids.Prefix, maxN int) []string {
	raw, present := obj[name]
	if !present {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok || len(arr) > maxN {
		f.Add("/"+name, apierrors.ValidationFailed)
		return nil
	}
	out := make([]string, 0, len(arr))
	for i, v := range arr {
		s, ok := v.(string)
		if !ok || !ids.Valid(prefix, s) {
			f.Add(jsonbody.Pointer("/"+name, itoa(i)), apierrors.ValidationFailed)
			continue
		}
		out = append(out, s)
	}
	return out
}

func itoa(i int) string {
	b, _ := json.Marshal(i) //nolint:errchkjson // an int
	return string(b)
}

// GetServerTransfer implements GET /api/application/servers/{server_id}/transfer.
func (h *Handlers) GetServerTransfer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	t, err := h.svc.GetTransfer(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, TransferJSON(t))
}

// StartServerTransfer implements POST /api/application/servers/{server_id}/transfer.
func (h *Handlers) StartServerTransfer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID, params openapi.StartServerTransferParams) {
	if !h.adminFirst(w, r, permissions.AdminServersTransfer) {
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
	in, err := parseTransferCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	res, err := h.svc.StartTransfer(r.Context(), authz.SubjectFrom(r.Context()), serverID, in, params.IdempotencyKey,
		func(t servers.Transfer) ([]byte, error) { return json.Marshal(TransferJSON(t)) })
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccepted(w, res.Body)
}

// CancelServerTransfer implements POST /api/application/servers/{server_id}/transfer/cancel.
func (h *Handlers) CancelServerTransfer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	t, err := h.svc.CancelTransfer(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	body, err := json.Marshal(TransferJSON(t))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccepted(w, body)
}

// RevertServerTransfer implements POST /api/application/servers/{server_id}/transfer/revert.
func (h *Handlers) RevertServerTransfer(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	t, err := h.svc.RevertTransfer(r.Context(), authz.SubjectFrom(r.Context()), serverID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	body, err := json.Marshal(TransferJSON(t))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccepted(w, body)
}

// ListTransfers implements GET /api/application/transfers.
func (h *Handlers) ListTransfers(w http.ResponseWriter, r *http.Request, params openapi.ListTransfersParams) {
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Transfer)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	f := servers.TransferFilter{AfterID: after, Limit: limit}
	var fields []problem.FieldError
	if params.State != nil {
		if *params.State != "active" && !openapi.TransferState(*params.State).Valid() {
			fields = append(fields, problem.Field("/state", apierrors.ValidationFailed))
		}
		f.State = string(*params.State)
	}
	if params.ServerId != nil {
		if !ids.Valid(ids.Server, *params.ServerId) {
			fields = append(fields, problem.Field("/server_id", apierrors.ValidationFailed))
		}
		f.ServerID = *params.ServerId
	}
	if params.NodeId != nil {
		if !ids.Valid(ids.Node, *params.NodeId) {
			fields = append(fields, problem.Field("/node_id", apierrors.ValidationFailed))
		}
		f.NodeID = *params.NodeId
	}
	if params.BatchId != nil {
		if !ids.Valid(ids.TransferBatch, *params.BatchId) {
			fields = append(fields, problem.Field("/batch_id", apierrors.ValidationFailed))
		}
		f.BatchID = *params.BatchId
	}
	if len(fields) > 0 {
		problem.Write(w, r, h.logger, problem.Validation(fields...))
		return
	}
	list, more, err := h.svc.ListTransfers(r.Context(), authz.SubjectFrom(r.Context()), f)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.TransferList{Data: make([]openapi.Transfer, 0, len(list))}
	for _, t := range list {
		out.Data = append(out.Data, TransferJSON(t))
	}
	if more && len(list) > 0 {
		out.NextCursor = page.Cursor(list[len(list)-1].ID)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateTransferBatch implements POST /api/application/transfers/batch.
func (h *Handlers) CreateTransferBatch(w http.ResponseWriter, r *http.Request, params openapi.CreateTransferBatchParams) {
	if !h.adminFirst(w, r, permissions.AdminServersTransfer) {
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
	in, err := parseBatchCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	subj := authz.SubjectFrom(r.Context())
	res, err := h.svc.CreateBatch(r.Context(), subj, in, params.IdempotencyKey, func(b servers.Batch) ([]byte, error) {
		return json.Marshal(BatchJSON(b, func(t servers.Transfer) bool { return h.svc.TransferVisible(r.Context(), subj, t) }))
	})
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccepted(w, res.Body)
}

// GetTransferBatch implements GET /api/application/transfers/batches/{batch_id}.
func (h *Handlers) GetTransferBatch(w http.ResponseWriter, r *http.Request, batchID openapi.TransferBatchID) {
	subj := authz.SubjectFrom(r.Context())
	b, err := h.svc.GetBatch(r.Context(), subj, batchID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, BatchJSON(b, func(t servers.Transfer) bool { return h.svc.TransferVisible(r.Context(), subj, t) }))
}

// CancelTransferBatch implements POST /api/application/transfers/batches/{batch_id}/cancel.
func (h *Handlers) CancelTransferBatch(w http.ResponseWriter, r *http.Request, batchID openapi.TransferBatchID) {
	subj := authz.SubjectFrom(r.Context())
	b, err := h.svc.CancelBatch(r.Context(), subj, batchID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	body, err := json.Marshal(BatchJSON(b, func(t servers.Transfer) bool { return h.svc.TransferVisible(r.Context(), subj, t) }))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	writeAccepted(w, body)
}
