package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/halvo/halvo/gen/ws"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// A panel can have maxSockets consoles open, and the owner of a server decides
// what its console says and how slowly a client reads it. So none of them ever
// holds a whole large message (S-08): beside the lines of its backlog a console
// needs memory for one line in each direction. A budget that all of them share
// would let the slow clients of one owner hold up the consoles of the others.

const (
	// smallMessage is up to which size a message of the node is read at once.
	smallMessage = 64 << 10
	// longestLine is a line of the contract as JSON: every byte can need six.
	longestLine = 6*ws.ServerOutputLinesMaxBytes + 16
	// textPart is how much of a long text is encoded for the client at a time.
	textPart = 4 << 10
)

// errMessage has no cause, which could quote the console of a server.
var errMessage = errors.New("compat: a large message of the node is not what the contract says")

// decodeMessage reads a message of the node. Of a large one it returns the last
// lines, as many as a backlog keeps. That loses nothing: a node sends the lines
// of a running server one by one, and only its own backlog in large parts.
func decodeMessage(r io.Reader) (ws.ServerMessage, error) {
	start, err := io.ReadAll(io.LimitReader(r, smallMessage+1))
	if err != nil {
		return nil, err
	}
	if len(start) <= smallMessage {
		return ws.DecodeServerMessage(start)
	}
	return decodeLines(io.MultiReader(bytes.NewReader(start), r))
}

// decodeLines reads a message with lines and holds one line at a time beside
// those it returns. No other message that the clients know is large.
func decodeLines(r io.Reader) (ws.ServerMessage, error) {
	d, err := strictjson.NewReader(r, longestLine, strictjson.Limits{MaxDepth: 2})
	if err != nil {
		return nil, err
	}
	// An error of a token comes back from every later call, also from End.
	token := func() any {
		t, _ := d.Token()
		return t
	}
	if token() != json.Delim('{') {
		return nil, errMessage
	}
	var kind any
	var last backlog
	for d.More() {
		switch token() {
		case "type":
			kind = token()
		case "lines":
			if token() != json.Delim('[') {
				return nil, errMessage
			}
			for d.More() {
				line, ok := token().(string)
				if !ok || len(line) > ws.ServerOutputLinesMaxBytes {
					return nil, errMessage
				}
				last.add(line)
			}
			token()
		default:
			return nil, errMessage
		}
	}
	token()
	if d.End() != nil {
		return nil, errMessage
	}
	switch kind {
	case ws.ServerOutput{}.MessageType():
		return ws.ServerOutput{Lines: last.lines}, nil
	case ws.ServerInstallOutput{}.MessageType():
		return ws.ServerInstallOutput{Lines: last.lines}, nil
	}
	return nil, errMessage
}

// writeEvent writes an event with at most one argument, and a long one in
// parts: escaped it can be six times as long, and the client can take its time.
func writeEvent(ctx context.Context, conn *websocket.Conn, event string, args []string) error {
	if len(args) == 0 || len(args[0]) <= textPart {
		data, err := json.Marshal(frame{Event: event, Args: args})
		if err != nil {
			return err
		}
		return conn.Write(ctx, websocket.MessageText, data)
	}
	around, err := json.Marshal(frame{Event: event, Args: []string{""}})
	if err != nil {
		return err
	}
	end := len(around) - len(`"]}`)
	w, err := conn.Writer(ctx, websocket.MessageText)
	if err != nil {
		return err
	}
	if _, err := w.Write(around[:end]); err != nil {
		return err
	}
	for rest := args[0]; rest != ""; {
		n := min(textPart, len(rest))
		for n < len(rest) && n > textPart-utf8.UTFMax && !utf8.RuneStart(rest[n]) {
			n--
		}
		part, err := json.Marshal(rest[:n])
		if err != nil {
			return err
		}
		if _, err := w.Write(part[1 : len(part)-1]); err != nil {
			return err
		}
		rest = rest[n:]
	}
	if _, err := w.Write(around[end:]); err != nil {
		return err
	}
	return w.Close()
}
