package http

import (
	"io"
	"net/http"
	"strconv"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// The node operations of TASK-0581: a POST starts a run and answers 202, a
// GET returns the latest one. The router's access class refuses API keys for
// the diagnostics and asks for sudo before a new bundle.

// GetNodeDockerDiskUsage implements GET .../docker/disk-usage.
func (h *Handlers) GetNodeDockerDiskUsage(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	run, err := h.svc.LatestRun(r.Context(), nodeID, infra.OperationDiskUsage)
	h.writeRun(w, r, http.StatusOK, run, err, diskUsageJSON)
}

// StartNodeDockerDiskUsage implements POST .../docker/disk-usage.
func (h *Handlers) StartNodeDockerDiskUsage(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	run, err := h.svc.StartDiskUsage(r.Context(), nodeID)
	h.writeRun(w, r, http.StatusAccepted, run, err, diskUsageJSON)
}

// GetNodeImagePrune implements GET .../docker/image-prune.
func (h *Handlers) GetNodeImagePrune(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	run, err := h.svc.LatestRun(r.Context(), nodeID, infra.OperationImagePrune)
	h.writeRun(w, r, http.StatusOK, run, err, imagePruneJSON)
}

// StartNodeImagePrune implements POST .../docker/image-prune.
func (h *Handlers) StartNodeImagePrune(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "dry_run")
	dryRun := flag(&f, obj, "dry_run", false)
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	run, err := h.svc.StartImagePrune(r.Context(), nodeID, dryRun)
	h.writeRun(w, r, http.StatusAccepted, run, err, imagePruneJSON)
}

// GetNodeDiagnostics implements GET .../diagnostics.
func (h *Handlers) GetNodeDiagnostics(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	run, err := h.svc.LatestRun(r.Context(), nodeID, infra.OperationDiagnostics)
	h.writeRun(w, r, http.StatusOK, run, err, diagnosticsJSON)
}

// CreateNodeDiagnostics implements POST .../diagnostics.
func (h *Handlers) CreateNodeDiagnostics(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var f jsonbody.Fields
	f.Only("", obj, "include_endpoints", "include_logs", "log_lines")
	o := infra.DiagnosticsOptions{IncludeEndpoints: flag(&f, obj, "include_endpoints", false),
		IncludeLogs: flag(&f, obj, "include_logs", true), LogLines: infra.DefaultDiagnosticsLogLines}
	if _, present := obj["log_lines"]; present {
		n, _ := f.Int("", obj, "log_lines", 1, infra.MaxDiagnosticsLogLines)
		o.LogLines = int(n)
	}
	if err := f.Err(); err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	run, err := h.svc.StartDiagnostics(r.Context(), nodeID, o)
	h.writeRun(w, r, http.StatusAccepted, run, err, diagnosticsJSON)
}

// DownloadNodeDiagnostics implements GET .../diagnostics/download.
func (h *Handlers) DownloadNodeDiagnostics(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	bundle, err := h.svc.DownloadDiagnostics(r.Context(), nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/plain; charset=utf-8")
	hdr.Set("Content-Length", strconv.Itoa(len(bundle.Content)))
	// The node exists, so nodeID is one of the panel's own IDs (S-12).
	hdr.Set("Content-Disposition", `attachment; filename="diagnostics-`+nodeID+`.txt"`)
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, bundle.Content)
}

func (h *Handlers) writeRun(w http.ResponseWriter, r *http.Request, status int, run infra.NodeRun, err error, view func(infra.NodeRun) any) {
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, status, view(run))
}

// flag reads an optional boolean member with its default.
func flag(f *jsonbody.Fields, obj jsonbody.Object, name string, absent bool) bool {
	if b := optionalBool(f, obj, name); b != nil {
		return *b
	}
	return absent
}

// runError is the problem type of a failed run, nil for any other.
func runError(run infra.NodeRun) *string {
	if run.State != infra.RunFailed {
		return nil
	}
	return new(problem.TypeURI(string(run.Error)))
}

func finishedAt(run infra.NodeRun) *time.Time {
	if run.FinishedAt == nil {
		return nil
	}
	return new(run.FinishedAt.UTC())
}

func diskUsageJSON(run infra.NodeRun) any {
	out := openapi.NodeDockerDiskUsageRun{State: openapi.NodeRunState(run.State), ErrorType: runError(run), CreatedAt: run.CreatedAt.UTC(), FinishedAt: finishedAt(run)}
	if u := run.DiskUsage; u != nil {
		out.Result = &openapi.NodeDockerDiskUsage{ContainersBytes: u.ContainersBytes, ImagesTotal: u.ImagesTotal, ImagesActive: u.ImagesActive,
			ImagesBytes: u.ImagesBytes, BuildCacheBytes: u.BuildCacheBytes, MeasuredAt: u.MeasuredAt.UTC()}
	}
	return out
}

func imagePruneJSON(run infra.NodeRun) any {
	out := openapi.NodeImagePruneRun{DryRun: run.DryRun, State: openapi.NodeRunState(run.State), ErrorType: runError(run), CreatedAt: run.CreatedAt.UTC(), FinishedAt: finishedAt(run)}
	if p := run.ImagePrune; p != nil {
		out.Result = &openapi.NodeImagePrune{DryRun: p.DryRun, ImagesRemoved: p.ImagesRemoved, ReclaimedBytes: p.ReclaimedBytes, Images: p.Images}
	}
	return out
}

func diagnosticsJSON(run infra.NodeRun) any {
	out := openapi.NodeDiagnosticsRun{IncludeEndpoints: run.Options.IncludeEndpoints, IncludeLogs: run.Options.IncludeLogs, LogLines: run.Options.LogLines,
		State: openapi.NodeRunState(run.State), ErrorType: runError(run), CreatedAt: run.CreatedAt.UTC(), FinishedAt: finishedAt(run)}
	if d := run.Diagnostics; d != nil {
		out.Result = &openapi.NodeDiagnostics{Content: d.Content, Bytes: len(d.Content), Sha256: d.SHA256, Redacted: d.Redacted}
	}
	return out
}
