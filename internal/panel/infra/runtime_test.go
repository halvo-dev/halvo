package infra

import (
	"errors"
	"strings"
	"testing"
	"time"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestPanelRejectsNonPrintableVersions(t *testing.T) {
	for _, suffix := range []string{"\u009b31m", "\u202e", "\u2066", "\u00a0", "é", "\ufffd", "\xff", "\x1b", " ", "\t", "\n"} {
		bad := "1.2.5" + suffix
		if versionText(bad) {
			t.Errorf("accepted non-printable version %q", bad)
		}
		for _, field := range []string{"docker", "containerd", "runc", "kernel", "installed", "fixed"} {
			t.Run(field+"/"+suffix, func(t *testing.T) {
				r := &daemonv1.NodeRuntimeReport{
					AdvisoryList:       daemonv1.AdvisoryListState_ADVISORY_LIST_STATE_VERIFIED,
					AdvisoriesIssuedAt: timestamppb.New(time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)),
					RuntimeVersions:    &daemonv1.RuntimeVersions{Runc: "1.2.5"},
					RuntimeAdvisories: []*daemonv1.RuntimeAdvisoryMatch{{Id: "CVE-2025-31133",
						Severity: daemonv1.AdvisorySeverity_ADVISORY_SEVERITY_HIGH,
						Matches:  []*daemonv1.RuntimeComponentMatch{{Component: daemonv1.RuntimeComponent_RUNTIME_COMPONENT_RUNC, Installed: "1.2.5", Fixed: "1.2.8"}}}},
				}
				if err := ValidateNodeRuntime(r); err != nil {
					t.Fatalf("valid control rejected: %v", err)
				}
				switch field {
				case "docker":
					r.RuntimeVersions.Docker = bad
				case "containerd":
					r.RuntimeVersions.Containerd = bad
				case "runc":
					r.RuntimeVersions.Runc = bad
				case "kernel":
					r.RuntimeVersions.Kernel = bad
				case "installed":
					r.RuntimeAdvisories[0].Matches[0].Installed = bad
				case "fixed":
					r.RuntimeAdvisories[0].Matches[0].Fixed = bad
				}
				if err := ValidateNodeRuntime(r); !errors.Is(err, ErrInvalidRuntimeReport) {
					t.Fatalf("accepted %q in %s: %v", bad, field, err)
				}
			})
		}
	}
	for _, good := range []string{"", "v1.2.5", "1.3.3-rc.10+dev-0ubuntu1", strings.Repeat("1", 64)} {
		if !versionText(good) {
			t.Errorf("rejected printable version %q", good)
		}
	}
	if versionText(strings.Repeat("1", 65)) {
		t.Error("accepted oversized version")
	}
}
