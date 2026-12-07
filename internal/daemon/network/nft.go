package network

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
)

// ExecNFT runs the host's nft without a shell: `nft -f -` with the generated
// script on stdin and `nft -j list table inet halvo`. Only daemon values reach
// it (S-12).
type ExecNFT struct{ Path string }

func (n ExecNFT) path() string {
	if n.Path != "" {
		return n.Path
	}
	return "nft"
}

func (n ExecNFT) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, n.path(), args...) //nolint:gosec // fixed nft path and fixed arguments; the script is daemon-generated (S-12)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, ErrUnavailable
		}
		return nil, errors.New("network: nft failed")
	}
	if out.Len() > 4<<20 {
		return nil, errors.New("network: nft output too large")
	}
	return out.Bytes(), nil
}

func (n ExecNFT) Apply(ctx context.Context, script string) error {
	_, err := n.run(ctx, []byte(script), "-f", "-")
	return err
}

func (n ExecNFT) List(ctx context.Context) ([]byte, error) {
	return n.run(ctx, nil, "-j", "list", "table", TableFamily, TableName)
}
