package restic

import (
	"bufio"
	"context"
	"errors"
	"io"
	"time"

	"github.com/halvo/halvo/internal/shared/secret"
)

// ListEntry contains only snapshot metadata. Ls never reads file contents or
// link targets. Paths are untrusted; consumers must validate them.
type ListEntry struct {
	Path    string    `json:"path"`
	Type    string    `json:"type"`
	Size    uint64    `json:"size"`
	ModTime time.Time `json:"mtime"`
}

// Ls streams the /data tree in restic's default, component-wise name order
// (directory before descendants). It uses the caller's repository read lease,
// so --no-lock avoids writing a restic lock. No sorting collector is enabled.
// ErrBounds means the bounded prefix was visited; callback errors survive
// cancellation and reaping of the child unchanged.
func (r *Runner) Ls(ctx context.Context, repo Repo, snapshot string, maxEntries int, visit func(ListEntry) error) error {
	if !validID(snapshot) || maxEntries < 1 || maxEntries > MaxLines || visit == nil {
		return ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := r.run(ctx, repo, []string{"ls", "--no-lock", "--recursive", "--", snapshot, "/data"}, secret.Secret{}, func(rd io.Reader) error {
		return decodeListing(ctx, rd, snapshot, maxEntries, visit)
	})
	return err
}

func decodeListing(ctx context.Context, rd io.Reader, snapshot string, maxEntries int, visit func(ListEntry) error) error {
	// Listings may exceed the generic decoder's 64-MiB aggregate budget
	// before reaching D38's million entries. Bound every record by 64 KiB
	// and depth 64 instead; maxEntries plus at most two framing records and
	// the runner's 60-s deadline bound total work without retaining the tree.
	rdJSON := bufio.NewReaderSize(rd, MaxLineBytes+1)
	var header struct {
		MessageType string `json:"message_type"`
		ID          string `json:"id"`
	}
	if err := decodeListingLine(ctx, rdJSON, &header); err != nil {
		return err
	}
	if header.MessageType != "snapshot" || header.ID != snapshot {
		return ErrJSON
	}
	count, roots := 0, 0
	for {
		var node struct {
			ListEntry
			MessageType string `json:"message_type"`
		}
		err := decodeListingLine(ctx, rdJSON, &node)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if node.MessageType != "node" {
			return ErrJSON
		}
		if node.Path == "/data" && node.Type == "dir" {
			roots++
			if roots > 1 || count > 0 {
				return ErrJSON
			}
			continue
		}
		if err = visit(node.ListEntry); err != nil {
			return err
		}
		count++
		if count >= maxEntries {
			return ErrBounds
		}
	}
}

func decodeListingLine(ctx context.Context, rd *bufio.Reader, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	line, err := rd.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return ErrBounds
	}
	if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
		return err
	}
	if len(line) > 0 && line[len(line)-1] == '\n' {
		line = line[:len(line)-1]
	}
	if len(line) > MaxLineBytes {
		return ErrBounds
	}
	return safeJSON(line, out)
}
