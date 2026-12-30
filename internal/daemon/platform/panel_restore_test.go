package platform

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/network"
)

// The node has the settings of revision 7, and the panel comes back with
// revision 5. If the panel was restored, revision 5 counts, and no start of a
// server is refused, also not after a start of halvod in between. If it was not,
// revision 5 is a late one and changes nothing.
//
// Task: TASK-0717 AC-02, AC-03
func TestSettingsAfterARestoreOfThePanel(t *testing.T) {
	for _, test := range []struct {
		name             string
		restored, starts bool // starts: halvod starts before the panel is back
	}{
		{"restored", true, false},
		{"restored, and halvod starts again", true, true},
		{"not restored", false, false},
		{"not restored, and halvod starts again", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, h, db := remoteController(t)
			sftp := &sftpModeRecorder{}
			c.sftp = sftp
			settings := func(revision uint64, reserve uint32, readOnly bool, level string) *daemonv1.NodeSettings {
				return &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1, MemoryReserveMib: reserve, SftpReadOnly: readOnly,
					Daemon: block(parseSettings(t, `{"log_level":"`+level+`"}`))}
			}
			inForce := func(what string, revision uint64, reserve uint32, readOnly bool, level string) {
				t.Helper()
				got, err := db.NodeSettings(t.Context())
				if err != nil || got.GetSettingsRevision() != revision || got.GetMemoryReserveMib() != reserve || c.applied != revision {
					t.Errorf("%s: stored %v, applied %d, %v", what, got, c.applied, err)
				}
				if on := sftp.current(t); on != readOnly {
					t.Errorf("%s: SFTP is read-only: %t", what, on)
				}
				if got := strings.ToLower(c.remote.config().LogLevel.String()); got != level {
					t.Errorf("%s: log level %s", what, got)
				}
				if err := c.guard.Require(); err != nil {
					t.Errorf("%s: a start is refused: %v", what, err)
				}
			}
			hello := func(s *daemonv1.NodeSettings) {
				t.Helper()
				if err := c.Hello(t.Context(), s); err != nil {
					t.Fatal(err)
				}
			}
			hello(settings(7, 1700, true, "debug"))
			inForce("before", 7, 1700, true, "debug")

			if test.restored {
				if err := db.PanelRestored(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := c.guard.Require(); err != nil {
					t.Fatal("a start is refused until the settings come:", err)
				}
			}
			if test.starts {
				h.start(h.local, "v1.13", "node_a", 1)
				guard := &network.Guard{Docker: c.guard.Docker, NFT: c.guard.NFT, Config: c.guard.Config, RequireSettings: true}
				if _, _, err := guard.Start(t.Context(), ""); err != nil {
					t.Fatal(err)
				}
				c = &nodeSettingsController{db: db, guard: guard, remote: h.remoteSettings, ownPorts: h.ownPorts, stateDir: h.dir, logger: h.logger}
				if err := c.attachSftp(t.Context(), sftp); err != nil {
					t.Fatal(err)
				}
				if on := sftp.current(t); !on || c.remote.config().LogLevel != slog.LevelDebug {
					t.Error("the stored settings are not in force until those of the panel come")
				}
			}

			manager := lockedManager(t, c, db)
			deliver := func(s *daemonv1.NodeSettings) *daemonv1.CommandResult {
				t.Helper()
				reply, err := manager.Submit(t.Context(), settingsPush(s))
				if err != nil {
					t.Fatal(err)
				}
				return reply.GetCommandResult()
			}
			hello(settings(5, 1500, false, "warn"))
			if test.restored {
				inForce("the settings of the restored panel", 5, 1500, false, "warn")
				hello(settings(4, 1400, true, "error"))
				deliver(settings(4, 1400, true, "error"))
				inForce("a late older one", 5, 1500, false, "warn")
				if r := deliver(settings(6, 1600, true, "error")); r.GetNodeSettings().GetSettingsRevision() != 6 {
					t.Error("the next change is not confirmed:", r)
				}
				inForce("the next change", 6, 1600, true, "error")
				return
			}
			r := deliver(settings(5, 1500, false, "warn"))
			if !test.starts {
				inForce("a late older one", 7, 1700, true, "debug")
				return
			}
			// Nothing is in force yet, so there is nothing to confirm.
			if r.GetNodeSettings() != nil || r.GetOutcome() != daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED || r.GetErrorCode() != "network_unavailable" {
				t.Error("answer to a late older one:", r)
			}
			if c.guard.Require() == nil {
				t.Error("a late older one lets servers start")
			}
			hello(settings(7, 1700, true, "debug"))
			inForce("the settings of the panel", 7, 1700, true, "debug")

			// Of revision 8 only the daemon block gets in force. The block of a late
			// revision 7 does not replace it.
			broken := settings(8, 1800, false, "error")
			broken.PanelOrigins = []string{"no origin"}
			if c.Hello(t.Context(), broken) == nil {
				t.Fatal("setup: the origins are valid")
			}
			hello(settings(7, 1700, true, "debug"))
			inForce("a late block", 7, 1700, true, "error")
		})
	}
}

// The panel was restored by a rollback to a version without the daemon block, and
// its numbers are lower than those the node has. The values in force stay. After
// the next update of the panel its block counts, also with such a number, and a
// late one from before the rollback does not.
//
// Task: TASK-0674, TASK-0717 AC-02
func TestTheBlockCountsAfterARestoreOfAnOlderPanel(t *testing.T) {
	c, _, db := remoteController(t)
	contract := "v1.13"
	c.remote.contract = func() string { return contract }
	hello := func(revision uint64, level string) {
		t.Helper()
		s := &daemonv1.NodeSettings{SettingsRevision: revision, ReservedSharedCores: 1}
		if level != "" {
			s.Daemon = block(parseSettings(t, `{"log_level":"`+level+`"}`))
		}
		if err := c.Hello(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	inForce := func(what, level string) {
		t.Helper()
		if got := strings.ToLower(c.remote.config().LogLevel.String()); got != level {
			t.Errorf("%s: log level %s, want %s", what, got, level)
		}
	}
	hello(9, "debug")
	inForce("before", "debug")
	if err := db.PanelRestored(t.Context()); err != nil {
		t.Fatal(err)
	}
	contract = "v1.12"
	hello(5, "")
	hello(6, "")
	inForce("with the older panel", "debug")
	contract = "v1.13"
	hello(7, "warn")
	inForce("after the update of the panel", "warn")
	hello(6, "error")
	inForce("a late one", "warn")
}

// Run gives the server manager both ways to the denylists of the file sessions:
// without TakeNext a list of a lower generation is ignored after a restore.
//
// Task: TASK-0717 AC-02
func TestRunWiresTheDenylists(t *testing.T) {
	b, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{" Denylist: denylists.Set,", " TakeNextDenylist: denylists.TakeNext,", "roots.Config{Denylists: denylists,"} {
		if !strings.Contains(string(b), option) {
			t.Errorf("%q is missing", option)
		}
	}
}
