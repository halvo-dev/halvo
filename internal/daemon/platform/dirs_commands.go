package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"

	"github.com/halvo/halvo/internal/daemon/platform/config"
)

// WithDirs runs a halvod command on the real paths of the configured
// directories (SPEC-0017 D13), which stay open meanwhile.
func WithDirs(c config.Config, command func(config.Config) error) error {
	c, dirs, err := ResolveDirs(c)
	if err != nil {
		return err
	}
	defer dirs.Close()
	return command(c)
}

// UninstallDirs is UninstallHost on the real paths: --purge lists and
// deletes the data a symlink leads to, where deleting the configured path
// would only remove the symlink. The symlinks are the operator's and stay;
// the ones that lead to nothing afterwards are named, since halvod refuses
// to start with them. Symlinks halvod would not start with make --purge
// refuse; without it no directory is touched.
func UninstallDirs(ctx context.Context, c config.Config, in io.Reader, out io.Writer) int {
	resolved, dirs, err := ResolveDirs(c)
	if err != nil {
		if c.Purge {
			sayf(out, "refused: %v. Nothing was changed.\n", err)
			return 1
		}
		return UninstallHost(ctx, c, in, out)
	}
	dirs.Close() // an open directory would keep its disk busy
	code := UninstallHost(ctx, resolved, in, out)
	if c.Purge {
		for _, link := range danglingLinks(dirs.Links) {
			say(out, "kept: the symlink "+link+", whose target is deleted; remove it before you install halvod again")
		}
	}
	return code
}

// danglingLinks are the followed symlinks that lead to nothing now.
func danglingLinks(links []DirLink) []string {
	var out []string
	for _, l := range links {
		for _, via := range l.Via {
			if _, err := os.Lstat(via); err != nil || slices.Contains(out, via) {
				continue
			}
			if _, err := os.Stat(via); errors.Is(err, os.ErrNotExist) {
				out = append(out, via)
			}
		}
	}
	return out
}
