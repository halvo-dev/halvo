// Package selfupdate is the daemon self-update of SPEC-0012 D15–D17, D34,
// D48 and D49(2) (D-SYS-10).
//
// The daemon (Service) accepts UpdateDaemon {run_id, version, channel}, the
// only values that cross from the panel. It fetches channels/<channel>.json,
// the manifest and the .deb for its own OS codename and architecture from
// its own --release-url through safehttp (D15, D38(11)), verifies them with
// the built-in release keys (internal/shared/release) and keeps its own
// channel index state in the update directory (/var/lib/halvod, root 0700).
// It stages the verified package, keeps the installed version's verified
// package in the cache for the rollback, copies the currently running halvod
// into the staging directory and starts that copy as the transient unit
// halvod-update-<run_id> (D16, D34): new code runs only as the daemon after
// the swap.
//
// The updater (Apply, `halvod update apply`) re-verifies index, manifest and
// the staged package, calls CheckIndexFresh immediately before dpkg -i
// (D48), installs, restarts halvod.service (running containers stay up) and
// judges the new daemon: it must reconnect to the panel with the new version
// (the reconnect marker the daemon writes after an authenticated Hello)
// within 5 minutes, stay connected and running for StableWindow (30 s) and
// then pass `halvod doctor --quick`; otherwise it reinstalls the
// re-verified previous package and restarts. A healthy update ends right
// after the stable window, not at the end of the 5 minutes.
//
// The run state lives in update-state.json (root 0600). Exactly one process
// writes it at a time: the daemon until the updater unit is started, the
// updater from then on, and the daemon again only when the updater unit has
// ended without a result. Whatever daemon runs afterwards settles the
// journaled UpdateDaemon command from that file, so the result reaches the
// panel on the stream or in Hello CommandStatus even across the restart.
package selfupdate
