//go:build !linux

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
)

var errArchiveSandbox = errors.New("backup: the archive helper requires Linux")

func NewArchiveSandbox(*os.File) *Sandbox { return &Sandbox{} }
func (*Sandbox) ArchiveHelper(context.Context, *os.File, *os.File) (*exec.Cmd, error) {
	return nil, errArchiveSandbox
}
func RunArchiveSandbox([]string) ArchiveFailure { return ArchiveRefused }
func ConfineArchiveHelper() ArchiveFailure      { return ArchiveRefused }
func LockHelperThread() func()                  { return func() {} }
