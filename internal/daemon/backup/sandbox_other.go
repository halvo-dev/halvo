//go:build !linux

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
)

type Mounts struct {
	DownloadLimitKiB       uint64
	Data, Meta, Repository *os.File
	SkipRepository         bool
	ReadOnlyRepository     bool
	AdmitGrowth            bool
	ReadsRepository        bool // a management command that shares the repository with readers
	GrowthBytes            uint64
	UID, GID               int
}
type Sandbox struct{}

func NewSandbox(Mounts, *os.File) *Sandbox { return &Sandbox{} }
func (*Sandbox) Close()                    {}
func (*Sandbox) Command(ctx context.Context, _ string, _ ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "/nonexistent/halvo-sandbox-requires-linux")
}
func RunSandbox([]string) error { return errors.New("backup: sandbox requires Linux") }

func (*Sandbox) BackupStatus() (int, uint32, bool) { return 0, 0, false }
func (*Sandbox) Status() (int, uint32, bool)       { return 0, 0, false }

func lockExecutionThread() func() { return func() {} }
