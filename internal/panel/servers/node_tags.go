package servers

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	genactivity "github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/activity"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/nodescope"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A node tag as a thing of its own, as the compatible API shows it (the
// locations of SPEC-0016 D16; TASK-0529). Its functions wait for each other
// (infra.Service.LockTagNames) and then lock the nodes in ID order; also runs
// after that, in the same transaction. also uses only the tx that it gets: a
// query on the pool or a call over the network would hold these locks while it
// waits, and with an exhausted pool wait for itself.

// ErrTagTaken refuses a tag that a node carries already.
var ErrTagTaken = problem.New(apierrors.Conflict, "A node has this tag already.")

func errInvalidTag() error {
	return problem.Validation(problem.Field("/tag", apierrors.ValidationFailed))
}

// errTagMoved: a node got the tag while the transaction took its locks.
var errTagMoved = problem.New(apierrors.Conflict, "The tag was changed at the same time. Try again.")

// tagAttempts bounds the attempts to lock the nodes of a tag.
const tagAttempts = 3

// AdminNodeTags returns the tags of the nodes that subj may read
// (admin.nodes.read), by node.
func (s *Service) AdminNodeTags(ctx context.Context, subj authz.Subject) (map[string][]string, error) {
	scope, err := nodescope.Scope(ctx, s.Authz, subj, permissions.AdminNodesRead)
	if err != nil {
		return nil, adminDecision(err)
	}
	return s.Infra.TagsOfNodes(ctx, scope)
}

// ChangeUnusedNodeTag runs also in a transaction in which no node carries tag.
// A tag without a node belongs to no node, so subj needs admin.nodes.manage on
// every node. ErrTagTaken if a node carries it, whether subj may see the node
// or not.
func (s *Service) ChangeUnusedNodeTag(ctx context.Context, subj authz.Subject, tag string, also func(context.Context, pgx.Tx) error) error {
	if err := s.tagCheck(s.requestCheck(ctx), subj, nil); err != nil {
		return err
	}
	if !infra.ValidTag(tag) {
		return errInvalidTag()
	}
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockTagNames(ctx, tx); err != nil {
			return err
		}
		nodes, err := s.Infra.NodesOfTag(ctx, tx, tag)
		if err != nil {
			return err
		}
		if err := s.tagCheck(s.lockedCheck(ctx, tx), subj, nil); err != nil {
			return err
		}
		if len(nodes) > 0 {
			return ErrTagTaken
		}
		return also(ctx, tx)
	})
}

// RenameNodeTag gives every node that carries tag newTag instead, all or none
// of them. subj needs admin.nodes.manage on each of these nodes, and on every
// node if no node carries the tag. ErrTagTaken if a node that subj may read
// carries newTag already. A node outside the grant does not refuse it, because
// that would tell its tags: the two tags become one, like after a change of
// the node settings, and also gets merged, so that it leaves alone what
// belongs to newTag. With an unchanged name it only runs also, under the same
// checks.
func (s *Service) RenameNodeTag(ctx context.Context, subj authz.Subject, tag, newTag string, also func(ctx context.Context, tx pgx.Tx, merged bool) error) error {
	if err := adminDecision(nodescope.Held(ctx, s.Authz, subj, permissions.AdminNodesManage)); err != nil {
		return err
	}
	nodes, err := s.Infra.NodesOfTag(ctx, s.Pool, tag)
	if err != nil {
		return err
	}
	if err := s.tagCheck(s.requestCheck(ctx), subj, nodes); err != nil {
		return err
	}
	if !infra.ValidTag(newTag) {
		return errInvalidTag()
	}
	for range tagAttempts {
		if err = s.renameNodeTag(ctx, subj, tag, newTag, also); !errors.Is(err, errTagMoved) {
			return err
		}
	}
	return err
}

func (s *Service) renameNodeTag(ctx context.Context, subj authz.Subject, tag, newTag string, also func(context.Context, pgx.Tx, bool) error) error {
	return db.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.Infra.LockTagNames(ctx, tx); err != nil {
			return err
		}
		nodes, err := s.Infra.NodesOfTag(ctx, tx, tag)
		if err != nil {
			return err
		}
		for _, id := range nodes {
			if err := s.Infra.LockNode(ctx, tx, id); err != nil && problem.CodeOf(err) != apierrors.NotFound {
				return err
			}
		}
		// The tags of a node change under its lock, so the nodes that are
		// locked keep theirs from here on.
		locked := nodes
		if nodes, err = s.Infra.NodesOfTag(ctx, tx, tag); err != nil {
			return err
		}
		if slices.ContainsFunc(nodes, func(id string) bool { return !slices.Contains(locked, id) }) {
			return errTagMoved
		}
		if err := s.tagCheck(s.lockedCheck(ctx, tx), subj, nodes); err != nil {
			return err
		}
		merged := false
		if tag != newTag {
			taken, err := s.Infra.NodesOfTag(ctx, tx, newTag)
			if err != nil {
				return err
			}
			if merged = len(taken) > 0; merged {
				scope, err := nodescope.Scope(uncached{ctx}, s.lockedCheck(ctx, tx).az, subj, permissions.AdminNodesRead)
				if err != nil && !errors.Is(err, nodescope.ErrDenied) {
					return err
				}
				// A node of nodes has both tags: it is one that subj manages.
				if slices.ContainsFunc(taken, func(id string) bool { return scope.Covers(id) || slices.Contains(nodes, id) }) {
					return ErrTagTaken
				}
			}
			if err := s.Infra.RenameTag(ctx, tx, nodes, tag, newTag); err != nil {
				return err
			}
			p, err := activity.Properties(genactivity.AdminNodeUpdateProperties{Changed: []string{"tags"}})
			if err != nil {
				return err
			}
			for _, id := range nodes {
				if err := s.recordAdmin(ctx, tx, subj, "", genactivity.AdminNodeUpdate, p, subject("node", id)); err != nil {
					return err
				}
			}
		}
		if err := also(ctx, tx, merged); err != nil {
			return err
		}
		return s.runBeforeCommit(ctx, tx)
	})
}

// tagCheck decides admin.nodes.manage on every one of nodes, and unrestricted
// without a node. The nodes are none that the request names, so one outside
// the grant is 403.
func (s *Service) tagCheck(c lockedCheck, subj authz.Subject, nodes []string) error {
	if len(nodes) == 0 {
		nodes = []string{""}
	}
	for _, id := range nodes {
		err := c.adminOnNode(subj, permissions.AdminNodesManage, id)
		if errors.Is(err, authz.ErrOtherNode) {
			err = authz.ErrDenied
		}
		if err != nil {
			return denied(err)
		}
	}
	return nil
}
