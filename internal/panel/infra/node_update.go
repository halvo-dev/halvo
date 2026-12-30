package infra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"

	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
)

// NodeIdentity is a change of a node's name and public URL (SPEC-0014 D24,
// `halvo node update`, updateNodeIdentity); nil keeps the current value.
type NodeIdentity struct {
	Name      *string
	PublicURL *string
}

// ErrNoChange refuses a NodeIdentity without a field.
var ErrNoChange = errors.New("infra: nothing to change")

// UpdateNodeIdentity changes a node's name and public URL under its row
// lock. The fields of the change get the domain check createNode uses (D27:
// HTTP and CLI never validate on their own); a stored address from before a
// rule stays until it is changed itself. admin:node.update records the changed
// fields (name, public_url) in the same transaction with the context's actor
// (the system for the CLI). The name of another node and a new address that
// another node has are a conflict with the field. The caller decides who may
// change the address: browsers send their data-path tokens there.
func (s *Service) UpdateNodeIdentity(ctx context.Context, nodeID string, in NodeIdentity) (Node, []string, error) {
	if in.Name == nil && in.PublicURL == nil {
		return Node{}, nil, ErrNoChange
	}
	if !ids.Valid(ids.Node, nodeID) {
		return Node{}, nil, ErrNodeNotFound
	}
	var node Node
	var changed []string
	err := db.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// The name is a unique key of the node row.
		if err := s.LockNodeExclusive(ctx, tx, nodeID); err != nil {
			return err
		}
		cur, err := s.GetNode(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		checked, err := s.checkIdentity(in)
		if err != nil {
			return err
		}
		name, publicURL := cur.Name, cur.PublicURL
		if checked.Name != nil {
			name = *checked.Name
		}
		if checked.PublicURL != nil {
			publicURL = *checked.PublicURL
		}
		changed = activity.Changed(
			activity.ChangedField{Name: "name", Changed: name != cur.Name},
			activity.ChangedField{Name: "public_url", Changed: publicURL != cur.PublicURL},
		)
		node = cur
		node.Name, node.PublicURL = name, publicURL
		if len(changed) == 0 {
			return nil
		}
		if slices.Contains(changed, "public_url") {
			if err := s.refuseAddressInUse(ctx, tx, nodeID, publicURL); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET name = $2, public_url = $3 WHERE id = $1`, nodeID, name, publicURL); err != nil {
			if db.IsUniqueViolation(err) {
				return conflict("name", "A node with this name exists.")
			}
			return fmt.Errorf("infra: update node: %w", err)
		}
		p, err := activity.Properties(genactivity.AdminNodeUpdateProperties{Changed: changed})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, activity.With(activity.Origin(ctx, authz.SubjectFrom(ctx)), genactivity.AdminNodeUpdate, p,
			genactivity.Subject{Type: "node", ID: nodeID}))
	})
	if err != nil {
		return Node{}, nil, err
	}
	if slices.Contains(changed, "public_url") {
		s.originsChanged()
	}
	return node, changed, nil
}

// refuseAddressInUse refuses the address of another node that is not
// decommissioned. Two nodes can still have one address, on purpose: createNode
// takes any, because a replacement is created at the address of a dead machine
// while that one is still in the list, and a port change of the daemon settings
// moves the address with the listener. So this is a check against mistakes and
// needs no lock on the other nodes.
func (s *Service) refuseAddressInUse(ctx context.Context, tx pgx.Tx, nodeID, publicURL string) error {
	rows, err := tx.Query(ctx, `SELECT public_url FROM infra.nodes WHERE id <> $1 AND decommissioned_at IS NULL`, nodeID)
	if err != nil {
		return fmt.Errorf("infra: node addresses: %w", err)
	}
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("infra: node addresses: %w", err)
	}
	address := nodeAuthority(publicURL)
	if slices.ContainsFunc(others, func(other string) bool { return nodeAuthority(other) == address }) {
		return conflict("public_url", "Another node has this address.")
	}
	return nil
}

// nodeAuthority is host:port of a normalized public URL, so that a default
// port and another spelling of an IPv6 address make no difference.
func nodeAuthority(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil {
		return publicURL
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	}
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return net.JoinHostPort(host, port)
}

func conflict(field, detail string) error {
	p := problem.New(apierrors.Conflict, detail)
	p.Fields = []problem.FieldError{problem.Field("/"+field, apierrors.Conflict)}
	return p
}
