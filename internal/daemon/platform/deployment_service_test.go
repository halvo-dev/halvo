//go:build !halvo_e2e

package platform

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The commands that change the service of a host end in the image before
// anything is stopped or deleted: the container runs on, and a purge would take
// its data away while it does.
//
// Task: TASK-0584 AC-01
// AC: SPEC-0017 AC-09 (D14)
func TestAttackImageRefusesTheCommandsOfTheService(t *testing.T) {
	c, base := purgeHost(t)
	c.ImageMode = true
	var log []string
	sys, containers := &loggedSystem{log: &log}, loggedContainers(&log)
	mounted := &fakeMounts{log: &log, points: []string{filepath.Join(realBase(t, base), "servers", "srv_a")}}
	// The command follows symlinks before it uninstalls. In the image it does
	// not get that far, so it does not speak of a disk to mount.
	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(base, "missing"), link); err != nil {
		t.Fatal(err)
	}
	for _, purge := range []bool{false, true} {
		c.Purge = purge
		var out bytes.Buffer
		o := UninstallOptions{Config: c, CgroupRoot: t.TempDir(), In: strings.NewReader("purge\n"), Out: &out, System: sys, Containers: containers, PanelInstalled: noPanel,
			EnvFile: filepath.Join(base, "halvod.env"), TLSDir: filepath.Join(base, "tls")}
		mounted.attach(&o)
		if code := Uninstall(t.Context(), o); code != 1 || !strings.Contains(out.String(), "Nothing was changed") || !strings.Contains(out.String(), "Remove the node") {
			t.Errorf("purge %v: exit %d, %s", purge, code, out.String())
		}
		refusal, linked := out.String(), c
		linked.BackupsDir = link
		out.Reset()
		if code := UninstallDirs(t.Context(), linked, strings.NewReader("purge\n"), &out); code != 1 || out.String() != refusal {
			t.Errorf("the command, purge %v: exit %d, %s", purge, code, out.String())
		}
	}
	if err := UpdateApply(t.Context(), c); !errors.Is(err, errImageMode) {
		t.Errorf("update apply: %v", err)
	}
	c.DockerConfig = filepath.Join(base, "daemon.json")
	for _, fresh := range []bool{false, true} {
		c.FreshInstall = fresh
		var out bytes.Buffer
		if code := SetupDocker(c, &out); code != 1 || !strings.HasPrefix(out.String(), errImageMode.Error()) {
			t.Errorf("setup-docker, fresh %v: exit %d, %s", fresh, code, out.String())
		}
		if _, err := os.Lstat(c.DockerConfig); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("setup-docker, fresh %v, wrote the file: %v", fresh, err)
		}
	}
	if len(sys.calls) != 0 || len(containers.removed) != 0 || len(log) != 0 {
		t.Errorf("changed the host: %q, %q, %q", sys.calls, containers.removed, log)
	}
	for _, kept := range []string{"state/node.key", "state/daemon.db", "servers", "backups"} {
		if _, err := os.Lstat(filepath.Join(base, kept)); err != nil {
			t.Error(err)
		}
	}
}
