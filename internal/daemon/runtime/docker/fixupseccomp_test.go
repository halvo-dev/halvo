package docker

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/daemon/server"
	"github.com/halvo/halvo/internal/shared/ids"
)

// T-C06: the fixup (CAP_DAC_READ_SEARCH) runs with the fixup seccomp
// profile, which allows neither handle call nor any socket call; the
// installer keeps Docker's default profile; no request can pick its own.
func TestFixupSeccompProfile(t *testing.T) {
	spec := dockerSpec()
	installer, err := taskHostConfig(server.InstallerRequest(spec, ids.New(ids.Command), "halvo/test-installer:m2", "/srv/v", "/srv/s", 1<<30, ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(installer.SecurityOpt, "|") != "no-new-privileges:true" {
		t.Fatalf("installer security %q", installer.SecurityOpt)
	}
	fixup, err := taskHostConfig(server.FixupRequest(spec, ids.New(ids.Command), 1, "halvo/test-installer:m2", "/srv/v", 988, 988))
	if err != nil {
		t.Fatal(err)
	}
	if len(fixup.SecurityOpt) != 2 || fixup.SecurityOpt[0] != "no-new-privileges:true" || !strings.HasPrefix(fixup.SecurityOpt[1], "seccomp=") {
		t.Fatalf("fixup security %q", fixup.SecurityOpt)
	}
	if strings.Contains(fixup.SecurityOpt[1], "unconfined") || fixup.NetworkMode != "none" || strings.Join(fixup.CapDrop, ",") != "ALL" {
		t.Fatalf("fixup host %+v", fixup)
	}
	var p seccompProfile
	if err = json.Unmarshal([]byte(strings.TrimPrefix(fixup.SecurityOpt[1], "seccomp=")), &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultAction != "SCMP_ACT_ERRNO" || p.DefaultErrnoRet != 1 {
		t.Fatalf("default %s %d", p.DefaultAction, p.DefaultErrnoRet)
	}
	allowed := map[string]seccompSyscall{}
	for _, rule := range p.Syscalls {
		for _, name := range rule.Names {
			if _, dup := allowed[name]; dup {
				t.Fatalf("%s listed twice", name)
			}
			allowed[name] = rule
		}
	}
	for _, name := range []string{
		"open_by_handle_at", "name_to_handle_at",
		"socket", "socketcall", "socketpair", "connect", "bind", "sendto", "sendmsg", "recvmsg",
		"ptrace", "process_vm_readv", "process_vm_writev", "personality", "kcmp", "pidfd_getfd",
		"mount", "umount2", "move_mount", "open_tree", "fsopen", "pivot_root", "chroot", "unshare", "setns",
		"bpf", "perf_event_open", "userfaultfd", "keyctl", "add_key", "request_key",
		"io_uring_setup", "io_uring_enter", "init_module", "finit_module", "kexec_load", "reboot",
	} {
		if rule, ok := allowed[name]; ok && rule.Action == "SCMP_ACT_ALLOW" {
			t.Errorf("%s is allowed", name)
		}
	}
	for _, name := range []string{"execve", "openat", "newfstatat", "getdents64", "fchownat", "lchown", "fchown", "exit_group"} {
		if allowed[name].Action != "SCMP_ACT_ALLOW" || len(allowed[name].Args) != 0 {
			t.Errorf("%s is not allowed: chown -R needs it", name)
		}
	}
	if c := allowed["clone"]; c.Action != "SCMP_ACT_ALLOW" || len(c.Args) != 1 || c.Args[0] != (seccompArg{Index: 0, Value: cloneNamespaceFlags, Op: "SCMP_CMP_MASKED_EQ"}) {
		t.Errorf("clone %+v", c)
	}
	if c := allowed["clone3"]; c.Action != "SCMP_ACT_ERRNO" || c.ErrnoRet == nil || *c.ErrnoRet != 38 {
		t.Errorf("clone3 %+v", c)
	}
	// A repeated capability adds the profile once; an unknown one is refused.
	twice := server.FixupRequest(spec, ids.New(ids.Command), 1, "halvo/test-installer:m2", "/srv/v", 988, 988)
	twice.CapAdd = append(twice.CapAdd, "DAC_READ_SEARCH")
	if h, err := taskHostConfig(twice); err != nil || len(h.SecurityOpt) != 2 {
		t.Fatalf("repeated capability: %v %v", h, err)
	}
	for _, c := range []string{"SYS_ADMIN", "SYS_PTRACE", "dac_read_search", ""} {
		bad := server.FixupRequest(spec, ids.New(ids.Command), 1, "halvo/test-installer:m2", "/srv/v", 988, 988)
		bad.CapAdd = []string{"CHOWN", c}
		if _, err := taskHostConfig(bad); !errors.Is(err, runtime.Failure("validation_failed")) {
			t.Fatalf("capability %q: %v", c, err)
		}
	}
}
