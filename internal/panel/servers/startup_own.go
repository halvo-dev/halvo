package servers

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/egg"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// The server's own startup line (SPEC-0002 D66, D72; TASK-0535): free text
// that only admin.servers.startup sets, and only while the egg is in shell
// mode. It takes the place of the egg's line under the same rules, so the
// daemon renders it in one pass and no variable value ever enters it (S-05,
// S-12). Everyone who reads the startup page sees it.

// ValidStartupCommand reports whether line may be a server's startup line,
// before its placeholders are checked against an egg.
func ValidStartupCommand(line string) bool {
	if len(line) > egg.MaxTemplateBytes || !utf8.ValidString(line) || !format.ValidShellText(line) {
		return false
	}
	for _, r := range line {
		if r >= 0x80 && r <= 0x9f {
			return false
		}
	}
	return true
}

// allowsStartupCommand reports whether a server of the egg can run line as
// its own startup line.
func allowsStartupCommand(def format.Definition, line string) bool {
	declared := func(name string) bool { _, ok := def.Variable(name); return ok }
	return def.Shell() && ValidStartupCommand(line) && format.ValidTemplate(line, declared)
}

func checkStartupCommand(def format.Definition, line *string) []problem.FieldError {
	if line == nil || allowsStartupCommand(def, *line) {
		return nil
	}
	return []problem.FieldError{problem.Field("/startup_command", apierrors.ValidationFailed)}
}

// startupArgv is the startup the server runs. A line that was stored in shell
// mode is without effect for an argv egg, whose elements are program
// arguments (S-12).
func startupArgv(def format.Definition, srv Server) []string {
	if srv.StartupCommand != nil && def.Shell() {
		return []string{*srv.StartupCommand}
	}
	return append([]string(nil), startupOf(def, srv.StartupLabel).Argv...)
}

// checkOwnStartupLines refuses an egg update that a server with its own
// startup line could not follow: to argv mode, or without a variable that the
// line names. Neither dropping the admin's line nor starting the server with
// a broken one is right. The caller holds the server rows.
func checkOwnStartupLines(ctx context.Context, tx pgx.Tx, eggID string, def format.Definition) error {
	own, err := store.New(tx).StartupCommandsOfEgg(ctx, &eggID)
	if err != nil {
		return dbErr("startup commands of egg", err)
	}
	for _, r := range own {
		if !allowsStartupCommand(def, r.StartupCommand) {
			return problem.New(apierrors.EggUpdateIncompatible, errIncompatibleText+fmt.Sprintf(" (server %s, its own startup command).", r.ID))
		}
	}
	return nil
}
