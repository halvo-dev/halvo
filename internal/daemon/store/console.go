package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

const consoleAliasesSchema = `CREATE TABLE IF NOT EXISTS console_aliases (alias_id TEXT PRIMARY KEY,canonical_id TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS console_aliases_canonical ON console_aliases(canonical_id);`

// missingAliases are the commands of an older halvod that are an alias without
// a row in console_aliases.
const missingAliases = ` FROM commands
WHERE CASE WHEN json_valid(data) THEN coalesce(json_extract(data,'$.Console.AliasOf'),'')<>'' ELSE 0 END
AND id NOT IN (SELECT alias_id FROM console_aliases)`

// ConsoleWrite journals only effect identity and outcome, never console text.
// Phase writing is durable before stdin; written is durable after a full write.
type ConsoleWrite struct {
	AliasOf      string `json:",omitempty"`
	Key          string
	State        daemonv1.ConsoleWriteState
	BytesWritten uint32
	Stop         bool
}

// ConsoleEffect returns the canonical command for this server-scoped key.
func (s *Store) ConsoleEffect(ctx context.Context, server, key string) (*Command, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT c.data FROM console_keys k JOIN commands c ON c.id=k.command_id WHERE k.server_id=? AND k.key=?", server, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Command
	err = json.Unmarshal(data, &c)
	return &c, err
}

func consoleAliases(ctx context.Context, tx *sql.Tx, c *Command) error {
	if c.Console == nil || c.Console.AliasOf != "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT c.data FROM console_aliases a JOIN commands c ON c.id=a.alias_id WHERE a.canonical_id=?", c.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var aliases []*Command
	for rows.Next() {
		var data []byte
		if err = rows.Scan(&data); err != nil {
			break
		}
		var alias Command
		if err = json.Unmarshal(data, &alias); err != nil {
			break
		}
		aliases = append(aliases, &alias)
	}
	if err == nil {
		err = rows.Err()
	}
	closeErr := rows.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	for _, alias := range aliases {
		copy := *c
		outcome := *c.Console
		copy.Console = &outcome
		copy.ID, copy.ReceivedAt = alias.ID, alias.ReceivedAt
		copy.Console.AliasOf = c.ID
		if c.Phase != "done" {
			copy.Phase = "alias"
		}
		if err = writeCommand(ctx, tx, &copy); err != nil {
			return err
		}
	}
	return nil
}
