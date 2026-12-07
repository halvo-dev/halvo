package authz

import (
	"context"
	"fmt"
	"time"

	"github.com/halvo/halvo/internal/panel/authz/store"
)

// ExportedServer is one server of an account export (TASK-0148 FT-P1): a
// server the user owns (Role "owner", no Permissions) or a subuser
// membership with its stored permissions (Role "subuser").
type ExportedServer struct {
	ServerID    string
	Name        string
	Role        string
	Permissions []string
	CreatedAt   time.Time
}

// ExportServers returns at most max of the user's owned servers and
// memberships, newest first, and whether more exist. It reads only rows
// of userID: the account export never contains another user's data.
func (s *Subusers) ExportServers(ctx context.Context, dbtx DBTX, userID string, maxRows int) ([]ExportedServer, bool, error) {
	if maxRows < 1 {
		return nil, false, fmt.Errorf("authz: export servers: bound %d", maxRows)
	}
	rows, err := store.New(dbtx).UserExportServers(ctx, store.UserExportServersParams{UserID: userID, Max: int32(min(maxRows, 1<<20)) + 1})
	if err != nil {
		return nil, false, fmt.Errorf("authz: export servers: %w", err)
	}
	more := len(rows) > maxRows
	if more {
		rows = rows[:maxRows]
	}
	out := make([]ExportedServer, 0, len(rows))
	for _, r := range rows {
		e := ExportedServer{ServerID: r.ServerID, Name: r.Name, Role: r.Role, CreatedAt: r.CreatedAt}
		if r.Role == "subuser" {
			e.Permissions = append([]string{}, r.Permissions...)
		}
		out = append(out, e)
	}
	return out, more, nil
}
