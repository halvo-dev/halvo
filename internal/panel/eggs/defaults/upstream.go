package defaults

import (
	"embed"
	"fmt"
	"io/fs"
)

// The files are the originals, but for two places in the Forge egg;
// upstream/SOURCES.md names where they come from and what is changed.
// Their license asks for its text in every copy, so it is embedded with them.
//
//go:embed upstream/*.json upstream/LICENSE.md
var upstream embed.FS

// Bundled is an egg of another project that every install gets once
// (eggs.Service.SeedBundled).
type Bundled struct {
	// Key identifies the egg in eggs.bundled_eggs, whatever its file says.
	Key string
	// Source is the file.
	Source []byte
}

// bundled lists the eggs in the order in which an install gets them.
var bundled = []struct{ key, file string }{
	{"bungeecord", "egg-bungeecord.json"},
	{"forge", "egg-forge-minecraft.json"},
	{"sponge", "egg-sponge--sponge-vanilla.json"},
	{"rust", "egg-rust.json"},
	{"ark", "egg-ark--survival-evolved.json"},
	{"csgo", "egg-counter--strike--global-offensive.json"},
	{"source", "egg-custom-source-engine-game.json"},
	{"gmod", "egg-garrys-mod.json"},
	{"insurgency", "egg-insurgency.json"},
	{"tf2", "egg-team-fortress2.json"},
	{"mumble", "egg-mumble-server.json"},
	{"teamspeak3", "egg-teamspeak3-server.json"},
}

// Upstream returns the eggs of other projects that Halvo ships.
func Upstream() ([]Bundled, error) {
	out := make([]Bundled, 0, len(bundled))
	for _, b := range bundled {
		src, err := fs.ReadFile(upstream, "upstream/"+b.file)
		if err != nil {
			return nil, fmt.Errorf("defaults: %w", err)
		}
		out = append(out, Bundled{Key: b.key, Source: src})
	}
	return out, nil
}
