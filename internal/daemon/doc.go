// Package daemon is the root of the Halvo Daemon: control channel, Docker
// runtime, file sandbox, SFTP, console and backups.
// See docs/architecture/03-daemon.md.
//
// internal/daemon must never import internal/panel (checked by tools/repocheck).
package daemon
