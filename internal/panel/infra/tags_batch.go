package infra

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/internal/panel/platform/db"
)

// TagsByNode returns the tags of the nodes with these IDs, sorted. A node
// without a tag is not in it.
func (s *Service) TagsByNode(ctx context.Context, dbtx db.DBTX, nodeIDs []string) (map[string][]string, error) {
	rows, err := dbtx.Query(ctx, `SELECT node_id, tag FROM infra.node_tags WHERE node_id = ANY($1::text[]) ORDER BY node_id, tag`, nodeIDs)
	if err != nil {
		return nil, fmt.Errorf("infra: tags by node: %w", err)
	}
	out := map[string][]string{}
	var id, tag string
	if _, err := pgx.ForEachRow(rows, []any{&id, &tag}, func() error {
		out[id] = append(out[id], tag)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("infra: tags by node: %w", err)
	}
	return out, nil
}
