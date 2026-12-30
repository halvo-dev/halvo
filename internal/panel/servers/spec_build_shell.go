package servers

import (
	"context"
	"slices"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// Shell mode, writable installers, the newer stops, the newer config file
// edits and the Hytale sign-in in the spec (SPEC-0002 D63, D68, D72; SPEC-0013
// D35).
// The spec carries the startup line as the egg has it: the panel puts no
// variable value into it, not even for a check (D65). A node before NodeLink
// v1.13 knows none of them, so every action that would run such an egg
// there is refused, and the egg never runs in another mode.

// addEggMode sets the startup mode and, for a spec with an installer, its
// root file system. An argv egg with a read-only installer leaves both unset,
// so its spec is the same as before v1.13.
func addEggMode(spec *daemonv1.ServerSpec, def format.Definition) {
	if def.Shell() {
		spec.StartupMode = daemonv1.StartupMode_STARTUP_MODE_SHELL
	}
	if def.WritableInstaller() && spec.Install != nil {
		spec.Install.Rootfs = daemonv1.InstallRootfs_INSTALL_ROOTFS_WRITABLE
	}
}

// eggSupported reports whether node can run servers of the egg. Shell mode, a
// writable installer, every stop but a command, SIGTERM and SIGINT, the Hytale
// sign-in and what NewerConfigFiles names belong to v1.13, the minor
// SupportsDeleteFiles stands for.
func eggSupported(node infra.Node, def format.Definition) bool {
	return !def.Shell() && !def.WritableInstaller() && knownStop(def.Stop) && !def.NewerConfigFiles() &&
		!slices.Contains(def.Features, format.FeatureHytale) || node.SupportsDeleteFiles()
}

// knownStop reports whether a node before v1.13 knows the stop. The zero
// definition (eggOf) has none, and needs nothing.
func knownStop(s format.Stop) bool {
	switch s.Kind {
	case format.StopSignal:
		return s.Signal != nil && (*s.Signal == "SIGTERM" || *s.Signal == "SIGINT")
	case format.StopCommand, "":
		return true
	default:
		return false
	}
}

// requireEggOnServers refuses a definition that the node of one of these
// servers cannot run, and names the server. The new generation of such a
// server would never reach its node, and backups, restores, downloads and
// resource updates need the spec of the current one. The nodes are read
// without a lock, because a node row comes before the egg and the servers that
// the caller holds (doc.go); if one goes back to an older daemon afterwards,
// nodelink.ForContract still refuses the spec.
func (s *Service) requireEggOnServers(ctx context.Context, dbtx db.DBTX, rows []store.ServersOfEggForUpdateRow, def format.Definition) error {
	if eggSupported(infra.Node{}, def) {
		return nil // every node runs it
	}
	checked := map[string]error{}
	for _, r := range rows {
		err, ok := checked[r.NodeID]
		if !ok {
			node, nodeErr := s.Infra.GetNode(ctx, dbtx, r.NodeID)
			if nodeErr != nil {
				return nodeErr
			}
			err = requireEggSupport(node, def)
			checked[r.NodeID] = err
		}
		if err != nil {
			return refusedTarget(r.ID, true, err)
		}
	}
	return nil
}

func requireEggSupport(node infra.Node, def format.Definition) error {
	if eggSupported(node, def) {
		return nil
	}
	p := problem.New(apierrors.FeatureUnavailable, "The egg uses shell mode, a writable installer, the native stop, SIGABRT or SIGKILL, the Hytale sign-in, or config files with a regular expression, array elements or placeholders in the file name, which require a NodeLink "+
		infra.DeleteFilesContractVersion+" or newer Hello.")
	p.Reason = "node_outdated"
	return p
}

// eggOf reads an egg's definition without a lock, for callers that already
// hold the server row, which comes after the egg in the lock order (doc.go).
// An egg update that commits after the read cannot slip through:
// nodelink.ForContract refuses the new spec for a node that does not know it.
// A missing egg yields the zero definition, which every node supports; the
// callers' own checks report it.
func (s *Service) eggOf(ctx context.Context, dbtx db.DBTX, eggID string) (format.Definition, error) {
	e, err := s.Eggs.Load(ctx, dbtx, eggID)
	if err != nil && problem.CodeOf(err) != apierrors.NotFound {
		return format.Definition{}, err
	}
	return e.Definition, nil
}

// requireEggOn is requireEggSupport for an egg by its ID.
func (s *Service) requireEggOn(ctx context.Context, dbtx db.DBTX, node infra.Node, eggID string) error {
	def, err := s.eggOf(ctx, dbtx, eggID)
	if err != nil {
		return err
	}
	return requireEggSupport(node, def)
}
