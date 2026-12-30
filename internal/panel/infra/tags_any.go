package infra

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/db"
)

// NodesWithAnyTag is NodesWithTags for the nodes that carry at least one of
// the tags. The empty text, which is no tag, stands for the nodes without one:
// the compatible API has a location for them (SPEC-0016 D16).
func (s *Service) NodesWithAnyTag(ctx context.Context, dbtx db.DBTX, scope authz.NodeScope, tags []string) ([]string, error) {
	filter, args := authz.NodeFilterSQL(scope, "n.id", 2)
	rows, err := dbtx.Query(ctx, `SELECT n.id FROM infra.nodes n
WHERE `+filter+` AND (EXISTS (SELECT 1 FROM infra.node_tags t WHERE t.node_id = n.id AND t.tag = ANY($1::text[]))
 OR '' = ANY($1::text[]) AND NOT EXISTS (SELECT 1 FROM infra.node_tags t WHERE t.node_id = n.id)) ORDER BY n.id`, append([]any{tags}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("infra: nodes with any tag: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("infra: nodes with any tag: %w", err)
	}
	return out, nil
}
