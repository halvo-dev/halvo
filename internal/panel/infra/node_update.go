package infra

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
// `halvo node update`); nil keeps the current value.
type NodeIdentity struct {
	Name      *string
	PublicURL *string
}

// ErrNoChange refuses a NodeIdentity without a field.
var ErrNoChange = errors.New("infra: nothing to change")

// UpdateNodeIdentity changes a node's name and public URL under its row
// lock. Validation is ValidateNodeInput, the domain check createNode uses
// (D27: HTTP and CLI never validate on their own), applied to the result;
// admin:node.update records the changed fields (name, public_url) in the
// same transaction with the context's actor (the system for the CLI).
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
		name, publicURL := cur.Name, cur.PublicURL
		if in.Name != nil {
			name = *in.Name
		}
		if in.PublicURL != nil {
			publicURL = *in.PublicURL
		}
		normalized, err := s.ValidateNodeInput(name, publicURL)
		if err != nil {
			return err
		}
		changed = activity.Changed(
			activity.ChangedField{Name: "name", Changed: name != cur.Name},
			activity.ChangedField{Name: "public_url", Changed: normalized != cur.PublicURL},
		)
		node = cur
		node.Name, node.PublicURL = name, normalized
		if len(changed) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET name = $2, public_url = $3 WHERE id = $1`, nodeID, name, normalized); err != nil {
			if db.IsUniqueViolation(err) {
				return problem.New(apierrors.Conflict, "A node with this name exists.")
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
