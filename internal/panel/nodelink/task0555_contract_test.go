package nodelink

import (
	"testing"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/infra"
)

// A server whose egg starts in a shell or installs packages is sent to a v1.13
// node as it is, and to no other: an older daemon would run the line as argv
// or the installer read-only (SPEC-0002 D72).
//
// Task: TASK-0555 AC-01 AC-04
// AC: SPEC-0002 AC-63
func TestTASK0555ShellAndWritableReachOnlyV113(t *testing.T) {
	negotiateV113(t)
	for name, spec := range map[string]*daemonv1.ServerSpec{
		"shell":    {ServerId: "srv_x", StartupMode: daemonv1.StartupMode_STARTUP_MODE_SHELL, StartupArgv: []string{"./start && echo done"}},
		"writable": {ServerId: "srv_x", Install: &daemonv1.InstallSpec{Rootfs: daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE}},
	} {
		msg := &daemonv1.GetServerResponse{Server: spec}
		for _, version := range SupportedContractVersions {
			got, ok := ForContract(msg, version)
			if version == infra.DeleteFilesContractVersion {
				if !ok || !proto.Equal(got, msg) {
					t.Errorf("%s for a %s node: %v, %v", name, version, got, ok)
				}
			} else if ok {
				t.Errorf("%s reaches a %s node: %v", name, version, got)
			}
		}
	}
}

// The scratch budget in a Hello is kept from a v1.13 node and costs an older
// (rolled back) one nothing but the field.
//
// Task: TASK-0555 AC-04
// AC: SPEC-0002 AC-61
func TestTASK0555HelloKeepsTheScratchBudgetOnlyForV113(t *testing.T) {
	negotiateV113(t)
	scratch := &daemonv1.InstallerScratch{Mode: daemonv1.InstallerScratchMode_INSTALLER_SCRATCH_MODE_MEASURED, LimitBytes: 4 << 30}
	hello := &daemonv1.HelloRequest{System: &daemonv1.SystemInfo{Os: "linux", InstallerScratch: scratch}}
	for _, version := range SupportedContractVersions {
		got, _, ok := helloForContract(hello, version)
		want := version == infra.DeleteFilesContractVersion
		if !ok || got.GetSystem().GetOs() != "linux" || (got.GetSystem().GetInstallerScratch() != nil) != want {
			t.Errorf("%s: %v, %v", version, got.GetSystem(), ok)
		}
	}
}
