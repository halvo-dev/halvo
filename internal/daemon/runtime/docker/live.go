package docker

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
