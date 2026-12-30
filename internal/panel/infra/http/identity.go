package http

import (
	"net/http"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// UpdateNodeIdentity implements PATCH /api/application/nodes/{node_id}/identity.
// Browsers send their data-path tokens to the address, and admin.nodes.manage on
// a node gives no access to its servers, so only a root admin's session in sudo
// mode changes it (S-01), also when the value is null, wrong or the same.
func (h *Handlers) UpdateNodeIdentity(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err == nil {
		if _, address := obj["public_url"]; address {
			err = h.checkRootSession(r)
		}
	}
	var in infra.NodeIdentity
	if err == nil {
		in, err = ParseNodeIdentity(obj)
	}
	var node infra.Node
	if err == nil {
		node, _, err = h.svc.UpdateNodeIdentity(r.Context(), nodeID, in)
	}
	var out openapi.Node
	if err == nil {
		out, err = h.node(r.Context(), node)
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, out)
}

// ParseNodeIdentity reads a NodeIdentityUpdate strictly: at least one field.
func ParseNodeIdentity(obj jsonbody.Object) (infra.NodeIdentity, error) {
	var f jsonbody.Fields
	f.Only("", obj, "name", "public_url")
	if len(obj) == 0 {
		f.Add("", apierrors.ValidationFailed)
	}
	var in infra.NodeIdentity
	if name, ok := f.String("", obj, "name", false); ok {
		in.Name = &name
	}
	if publicURL, ok := f.String("", obj, "public_url", false); ok {
		in.PublicURL = &publicURL
	}
	return in, f.Err()
}

// CheckNodeAddress implements POST /api/application/nodes/{node_id}/identity/check.
// Its access class (auth_trust) admits only a root admin's session in sudo mode.
func (h *Handlers) CheckNodeAddress(w http.ResponseWriter, r *http.Request, nodeID openapi.NodeID) {
	if !h.adminNode(w, r, permissions.AdminNodesManage, nodeID) {
		return
	}
	obj, err := jsonbody.Read(r)
	var f jsonbody.Fields
	var publicURL string
	if err == nil {
		f.Only("", obj, "public_url")
		publicURL, _ = f.String("", obj, "public_url", true)
		err = f.Err()
	}
	var check infra.AddressCheck
	if err == nil {
		check, err = h.svc.CheckNodeAddress(r.Context(), authz.SubjectFrom(r.Context()).UserID, nodeID, publicURL)
	}
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusOK, addressCheckJSON(check))
}

func addressCheckJSON(c infra.AddressCheck) openapi.NodeAddressCheck {
	out := openapi.NodeAddressCheck{Result: openapi.NodeAddressCheckResult(c.Result)}
	if cert := c.Certificate; cert != nil {
		out.Certificate = &openapi.NodeAddressCertificate{NamesHost: cert.NamesHost, SelfSigned: cert.SelfSigned, Trusted: cert.Trusted,
			ValidFrom: cert.ValidFrom.UTC(), ExpiresAt: cert.ExpiresAt.UTC()}
	}
	return out
}
