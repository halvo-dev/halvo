//go:build race

package configfile

// raceEnabled slows go-toml/v2 and the scanners 50–80×, so timing limits
// are asserted only in normal builds (the daemon is never built with -race).
const raceEnabled = true
