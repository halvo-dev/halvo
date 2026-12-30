package infra

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Node tags (SPEC-0014 D20, P-INFRA-03): lowercase [a-z0-9-]{1,32}, at most
// MaxNodeTags per node, set through updateNodeSettings (admin.nodes.manage).
// Tags replace locations (as in Pelican); node lists filter by them (AND)
// and auto-deployment picks among the nodes that carry every requested tag
// (D21).
const (
	MaxNodeTags   = 16
	MaxFilterTags = 16
	// MaxDeployTags bounds ServerDeploy.tags (D21).
	MaxDeployTags = 8
)

var tagPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// ValidTag reports whether t is a node tag.
func ValidTag(t string) bool { return tagPattern.MatchString(t) }

// NormalizeTags checks a tag list (each a ValidTag, at most limit, no
// duplicates) and returns it sorted. bad is the index of the first invalid
// entry, -1 for a list-level error (too many, a duplicate) and -2 for none.
func NormalizeTags(tags []string, limit int) (out []string, bad int) {
	if len(tags) > limit {
		return nil, -1
	}
	out = make([]string, 0, len(tags))
	for i, t := range tags {
		if !ValidTag(t) {
			return nil, i
		}
		if slices.Contains(out, t) {
			return nil, -1
		}
		out = append(out, t)
	}
	slices.Sort(out)
	return out, -2
}

// ParseTagFilter reads listNodes' tags query parameter: 1–16 comma-separated
// tags (validation_failed at /tags otherwise).
func ParseTagFilter(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	tags, bad := NormalizeTags(parts, MaxFilterTags)
	if bad != -2 || len(tags) == 0 {
		return nil, problem.Validation(problem.Field("/tags", apierrors.ValidationFailed))
	}
	return tags, nil
}

// NodeTags returns the node's tags, sorted.
func (s *Service) NodeTags(ctx context.Context, dbtx db.DBTX, nodeID string) ([]string, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	rows, err := dbtx.Query(ctx, `SELECT tag FROM infra.node_tags WHERE node_id = $1 ORDER BY tag`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("infra: node tags: %w", err)
	}
	tags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("infra: node tags: %w", err)
	}
	return tags, nil
}

// SetNodeTags replaces the node's tags (normalized by the caller) in the
// caller's transaction, which holds the node row (LockNode). It reports
// whether the set changed.
func (s *Service) SetNodeTags(ctx context.Context, tx pgx.Tx, nodeID string, tags []string) (bool, error) {
	old, err := s.NodeTags(ctx, tx, nodeID)
	if err != nil {
		return false, err
	}
	if slices.Equal(old, tags) {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM infra.node_tags WHERE node_id = $1`, nodeID); err != nil {
		return false, fmt.Errorf("infra: clear node tags: %w", err)
	}
	if len(tags) > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO infra.node_tags (node_id, tag) SELECT $1, unnest($2::text[])`, nodeID, tags); err != nil {
			return false, fmt.Errorf("infra: set node tags: %w", err)
		}
	}
	return true, nil
}

// NodesWithTags returns the IDs of the nodes in scope that carry every tag
// (AND, the parity bug note of P-SRV-02), in ID order. An empty tag list
// matches every node in scope.
func (s *Service) NodesWithTags(ctx context.Context, dbtx db.DBTX, scope authz.NodeScope, tags []string) ([]string, error) {
	if dbtx == nil {
		dbtx = s.pool
	}
	filter, args := authz.NodeFilterSQL(scope, "n.id", 3)
	rows, err := dbtx.Query(ctx, `SELECT n.id FROM infra.nodes n
WHERE `+filter+` AND (SELECT count(*) FROM infra.node_tags t WHERE t.node_id = n.id AND t.tag = ANY($1::text[])) = $2
ORDER BY n.id`, append([]any{tags, len(tags)}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("infra: nodes with tags: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("infra: nodes with tags: %w", err)
	}
	return out, nil
}

// TagsOfNodes returns the tags of every node in scope, sorted; a node without
// a tag has an empty list (TASK-0529).
func (s *Service) TagsOfNodes(ctx context.Context, scope authz.NodeScope) (map[string][]string, error) {
	filter, args := authz.NodeFilterSQL(scope, "n.id", 1)
	rows, err := s.pool.Query(ctx, `SELECT n.id, ARRAY(SELECT t.tag FROM infra.node_tags t WHERE t.node_id = n.id ORDER BY t.tag)
FROM infra.nodes n WHERE `+filter, args...)
	if err != nil {
		return nil, fmt.Errorf("infra: tags of nodes: %w", err)
	}
	out := map[string][]string{}
	var id string
	var tags []string
	if _, err := pgx.ForEachRow(rows, []any{&id, &tags}, func() error {
		out[id] = slices.Clone(tags)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("infra: tags of nodes: %w", err)
	}
	return out, nil
}

// LockTagNames makes the callers that decide on the existence of a tag wait
// for each other. It comes before every row lock.
func (s *Service) LockTagNames(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('infra.node_tags.names', 0))`); err != nil {
		return fmt.Errorf("infra: lock tag names: %w", err)
	}
	return nil
}

// NodesOfTag returns the IDs of all nodes that carry tag, in ID order. It
// knows no scope: the caller decides on each of them.
func (s *Service) NodesOfTag(ctx context.Context, dbtx db.DBTX, tag string) ([]string, error) {
	rows, err := dbtx.Query(ctx, `SELECT node_id FROM infra.node_tags WHERE tag = $1 ORDER BY node_id`, tag)
	if err != nil {
		return nil, fmt.Errorf("infra: nodes of a tag: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("infra: nodes of a tag: %w", err)
	}
	return out, nil
}

// RenameTag gives the nodes, which the caller holds with LockNode, newTag
// instead of tag.
func (s *Service) RenameTag(ctx context.Context, tx pgx.Tx, nodeIDs []string, tag, newTag string) error {
	if _, err := tx.Exec(ctx, `UPDATE infra.node_tags SET tag = $3 WHERE tag = $2 AND node_id = ANY($1::text[])`, nodeIDs, tag, newTag); err != nil {
		return fmt.Errorf("infra: rename tag: %w", err)
	}
	return nil
}
