// Package record holds the recording harness for the golden fixtures of the
// compatibility API (SPEC-0016 D35, TASK-0617): the route inventory, the
// recorded cases, the runner that drives a real Pterodactyl or Pelican panel
// over HTTP, and the comparison of two recordings.
//
// The runner only knows what an HTTP client of the panels sees. The one
// exception is stack/hook.php, a small helper inside the panel container
// that prepares states no client can reach (seed rows, a server that is
// being restored, a cleared rate limiter).
package record
