package docker

import (
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"
)

// ContainerValues are the daemon's settings that a new server container gets.
// The panel may change them while the daemon runs (SPEC-0017 D9).
type ContainerValues struct {
	LogMaxSize string
	LogMaxFile int
	Timezone   string // "" is UTC
}

// values are those of the moment.
func (r *Runtime) values() ContainerValues {
	if r.config.Values != nil {
		return r.config.Values()
	}
	return ContainerValues{LogMaxSize: r.config.LogMaxSize, LogMaxFile: r.config.LogMaxFile, Timezone: r.config.Timezone}
}

// logConfig gives a container Docker's log driver "local". The driver compresses
// all files but the newest unless it is told not to, and Docker does not start a
// container that has compression and only one file.
func logConfig(v ContainerValues) container.LogConfig {
	options := map[string]string{"max-size": v.LogMaxSize, "max-file": strconv.Itoa(v.LogMaxFile)}
	if v.LogMaxFile == 1 {
		options["compress"] = "false"
	}
	return container.LogConfig{Type: "local", Config: options}
}

// logBytes is what a container may use for its log with the options it was
// created with; 0 if they are not those of halvod.
func logBytes(options map[string]string) uint64 {
	size := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(options["max-size"]), "b"), "i")
	shift := 0
	for i, unit := range []string{"k", "m", "g"} {
		if rest, ok := strings.CutSuffix(size, unit); ok {
			size, shift = rest, 10*(i+1)
		}
	}
	n, err := strconv.ParseUint(size, 10, 32)
	files, filesErr := strconv.ParseUint(options["max-file"], 10, 16)
	if err != nil || filesErr != nil {
		return 0
	}
	return n * files << shift
}
