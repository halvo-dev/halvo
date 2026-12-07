package macvlan

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
)

// ExecNFT runs the host's nft without a shell (`nft -f -`, `nft -j list
// table <family> <table>`); only daemon-generated text reaches it (S-12).
type ExecNFT struct{}

func run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nft", args...) //nolint:gosec // fixed program; arguments and script are daemon-generated (S-12)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, ErrGuardFailed
		}
		return nil, errors.New("macvlan: nft failed: " + firstLine(errOut.String()))
	}
	if out.Len() > 4<<20 {
		return nil, errors.New("macvlan: nft output too large")
	}
	return out.Bytes(), nil
}

func (ExecNFT) Apply(ctx context.Context, script string) error {
	_, err := run(ctx, []byte(script), "-f", "-")
	return err
}

func (ExecNFT) List(ctx context.Context, family, table string) ([]byte, error) {
	return run(ctx, nil, "-j", "list", "table", family, table)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(line) > 200 {
		line = line[:200]
	}
	return line
}
