package network

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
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
		said, _, _ := strings.Cut(strings.TrimSpace(errOut.String()), "\n")
		return nil, fmt.Errorf("network: nft failed: %s", said[:min(len(said), maxSaid)])
	}
	if out.Len() > 4<<20 {
		return nil, errors.New("network: nft output too large")
	}
	return out.Bytes(), nil
}

func (n ExecNFT) Apply(ctx context.Context, script string) error {
	if _, err := n.run(ctx, []byte(script), "-f", "-"); err != nil {
		return ScriptError(script, err)
	}
	return nil
}

// maxSaid bounds what an error repeats of the message of nft.
const maxSaid = 300

// ruleWithoutModule is what nft says about a rule for which the kernel has no
// module. It names the place in the script, and not the module.
var ruleWithoutModule = regexp.MustCompile(`/dev/stdin:(\d+):[\d-]+: Error: Could not process rule: No such file or directory`)

// ScriptError is the error for a script of this package that nft refused with
// err, which has the first line of its message. It names a missing kernel module.
func ScriptError(script string, err error) error {
	m := ruleWithoutModule.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	lines := strings.Split(script, "\n")
	if at, aerr := strconv.Atoi(m[1]); aerr != nil || at < 1 || at > len(lines) || !strings.Contains(lines[at-1], " fib ") {
		return err
	}
	return fmt.Errorf("network: the kernel cannot load its module nft_fib_inet, which the firewall of the servers needs (install the kernel package that has it, or restart the node if its kernel was updated; `modprobe nft_fib_inet` shows the reason): %w", err)
}

func (n ExecNFT) List(ctx context.Context) ([]byte, error) {
	return n.run(ctx, nil, "-j", "list", "table", TableFamily, TableName)
}
