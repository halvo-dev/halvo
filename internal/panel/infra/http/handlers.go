// Package http holds the infra module's REST handlers (/api/application/nodes).
package http

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/page"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// Handlers implements the node operations of the generated ServerInterface.
type Handlers struct {
	svc       *infra.Service
	authz     *authz.Authorizer
	logger    *slog.Logger
	resources NodeResources
}

// New returns the node handlers.
func New(svc *infra.Service, az *authz.Authorizer, logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{svc: svc, authz: az, logger: logger}
}

// adminNode decides the admin permission p on the node nodeID (SPEC-0010
// D4, D27; TASK-0092; S-01): 403 for a subject that holds p on no node,
// 404 for one that holds it on other nodes only (P-PERM-04).
func (h *Handlers) adminNode(w http.ResponseWriter, r *http.Request, p permissions.Permission, nodeID string) bool {
	return h.decide(w, r, nodescope.CheckNode(r.Context(), h.authz, authz.SubjectFrom(r.Context()), p, nodeID))
}

// adminAll decides p unrestricted (the node-independent decisions: node
// creation and enrollment tokens need admin.nodes.manage on every node,
// TASK-0090 N4).
func (h *Handlers) adminAll(w http.ResponseWriter, r *http.Request, p permissions.Permission) bool {
	return h.decide(w, r, nodescope.Independent(r.Context(), h.authz, authz.SubjectFrom(r.Context()), p))
}

func (h *Handlers) decide(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, nodescope.ErrOtherNode):
		err = problem.New(apierrors.NotFound, "")
	case errors.Is(err, nodescope.ErrDenied):
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	problem.Write(w, r, h.logger, err)
	return false
}

func nodeJSON(n infra.Node, now, panelStartedAt time.Time) openapi.Node {
	status := n.Status(now)
	out := openapi.Node{Id: n.ID, Name: n.Name, PublicUrl: n.PublicURL, Status: openapi.NodeStatus(status), DaemonVersion: n.DaemonVersion,
		UsernsRemap: n.UsernsRemap, SftpHostKeyFingerprint: n.SftpHostKeyFingerprint}
	if n.SftpPort != nil {
		port := int(*n.SftpPort)
		out.SftpPort = &port
	}
	if n.EnrolledAt != nil {
		t := n.EnrolledAt.UTC()
		out.EnrolledAt = &t
	}
	if n.LastSeenAt != nil {
		t := n.LastSeenAt.UTC()
		out.LastSeenAt = &t
	}
	if n.DecommissionedAt != nil {
		t := n.DecommissionedAt.UTC()
		out.DecommissionedAt = &t
	}
	start, end := n.LastOutageStartedAt, n.LastOutageEndedAt
	if status == infra.StatusPendingEnrollment || n.LastSeenAt == nil {
		start, end = nil, nil
	} else if status == infra.StatusOffline && !n.LastSeenAt.Before(panelStartedAt) {
		start, end = n.LastSeenAt, nil
	}
	if start != nil {
		t := start.UTC()
		out.LastOutageStartedAt = &t
	}
	if end != nil {
		t := end.UTC()
		out.LastOutageEndedAt = &t
	}
	return out
}

// enrollmentJSON is the only place the token and command leave the
// secret.Secret type: the response that shows them once.
func enrollmentJSON(e infra.Enrollment) openapi.Enrollment {
	out := openapi.Enrollment{Token: e.Token.Reveal(), ExpiresAt: e.ExpiresAt.UTC(), Command: e.Command.Reveal()}
	if e.PanelFingerprint != "" {
		fp := e.PanelFingerprint
		out.PanelFingerprint = &fp
	}
	return out
}

// ListNodes implements GET /api/application/nodes.
func (h *Handlers) ListNodes(w http.ResponseWriter, r *http.Request, params openapi.ListNodesParams) {
	scope, err := nodescope.Scope(r.Context(), h.authz, authz.SubjectFrom(r.Context()), permissions.AdminNodesRead)
	if !h.decide(w, r, err) {
		return
	}
	after, limit, err := page.Params(params.Limit, params.Cursor, ids.Node)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	var tags []string
	if params.Tags != nil {
		// SPEC-0014 D20: 1–16 tags, every one of which a listed node carries.
		if tags, err = infra.ParseTagFilter(*params.Tags); err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
	}
	nodes, err := h.svc.ListNodesTagged(r.Context(), scope, tags, after, limit+1)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.NodeList{Data: []openapi.Node{}}
	if len(nodes) > limit {
		nodes = nodes[:limit]
		out.NextCursor = page.Cursor(nodes[len(nodes)-1].ID)
	}
	for _, n := range nodes {
		nj, err := h.node(r.Context(), n)
		if err != nil {
			problem.Write(w, r, h.logger, err)
			return
		}
		out.Data = append(out.Data, nj)
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ParseNodeCreate reads a NodeCreateRequest strictly.
func ParseNodeCreate(obj jsonbody.Object) (name, publicURL string, err error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "public_url")
	name, _ = f.String("", obj, "name", true)
	publicURL, _ = f.String("", obj, "public_url", true)
	return name, publicURL, f.Err()
}

// CreateNode implements POST /api/application/nodes.
func (h *Handlers) CreateNode(w http.ResponseWriter, r *http.Request) {
	if !h.adminAll(w, r, permissions.AdminNodesManage) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	name, publicURL, err := ParseNodeCreate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	node, enr, err := h.svc.CreateNode(r.Context(), name, publicURL)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	nj, err := h.node(r.Context(), node)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, openapi.NodeCreated{Node: nj, Enrollment: enrollmentJSON(enr)})
}

// GetNode implements GET /api/application/nodes/{node_id}.
func (h *Handlers) GetNode(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesRead, nodeID) {
		return
	}
	node, err := h.svc.GetNode(r.Context(), nil, nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out, err := h.node(r.Context(), node)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// CreateEnrollmentToken implements POST /api/application/nodes/{node_id}/enrollment-token.
func (h *Handlers) CreateEnrollmentToken(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminAll(w, r, permissions.AdminNodesManage) {
		return
	}
	enr, err := h.svc.IssueEnrollmentToken(r.Context(), nodeID)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusCreated, enrollmentJSON(enr))
}
