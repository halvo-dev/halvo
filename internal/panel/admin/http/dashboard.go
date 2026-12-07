package http

import (
	"errors"
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/admin/dashboard"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

func countsJSON(c dashboard.ServerCounts) openapi.ServerStateCounts {
	return openapi.ServerStateCounts{Total: c.Total, Running: c.Running, Starting: c.Starting, Stopping: c.Stopping,
		Offline: c.Offline, Unknown: c.Unknown, Installing: c.Installing, Suspended: c.Suspended}
}

// GetAdminDashboard implements GET /api/application/dashboard (D14, D31):
// only the widgets the caller holds the permission of; 403 without any
// admin grant.
func (h *Handlers) GetAdminDashboard(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil {
		return
	}
	d, err := o.Dashboard.Admin(r.Context(), authz.SubjectFrom(r.Context()))
	if errors.Is(err, dashboard.ErrNoAdmin) {
		err = problem.New(apierrors.Forbidden, "You lack the permission for this action.")
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	out := openapi.AdminDashboard{PanelVersion: d.PanelVersion, HelpLinks: make([]openapi.DashboardHelpLink, 0, len(d.HelpLinks)),
		AdminsWithoutMfa: d.AdminsWithoutMfa, OnboardingNodes: d.OnboardingNodes, OnboardingEggs: d.OnboardingEggs,
		OnboardingBackupTarget: d.OnboardingBackupTarget, OnboardingMail: d.OnboardingMail}
	for _, l := range d.HelpLinks {
		out.HelpLinks = append(out.HelpLinks, openapi.DashboardHelpLink{LabelKey: l.LabelKey, Url: l.URL})
	}
	if d.Nodes != nil {
		out.Nodes = &openapi.DashboardNodeCounts{Online: d.Nodes.Online, Total: d.Nodes.Total}
	}
	if d.Servers != nil {
		c := countsJSON(*d.Servers)
		out.Servers = &c
	}
	if d.Users != nil {
		out.Users = &openapi.DashboardUserCounts{Total: d.Users.Total, Suspended: d.Users.Suspended}
	}
	if d.Health != nil {
		out.Health = &openapi.DashboardHealth{Status: openapi.HealthCheckStatus(d.Health.Status), FailedCount: d.Health.FailedCount, Stale: d.Health.Stale}
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// GetClientDashboard implements GET /api/client/dashboard (D14, D31): the
// caller's visible servers only.
func (h *Handlers) GetClientDashboard(w http.ResponseWriter, r *http.Request) {
	o := h.ops(w, r)
	if o == nil {
		return
	}
	c, err := o.Dashboard.Client(r.Context(), authz.SubjectFrom(r.Context()))
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, openapi.ClientDashboard{Servers: countsJSON(c)})
}
