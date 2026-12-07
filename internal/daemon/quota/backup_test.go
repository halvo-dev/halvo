//go:build linux || darwin

package quota

import (
	"errors"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

func TestBackupManagerKeepsSeparateRootNamespace(t *testing.T) {
	m, k, rows, server := testManager(t)
	repo := ids.New(ids.BackupRepository)
	if err := m.Provision(t.Context(), repo, 1<<20); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal("data manager accepted repository", err)
	}
	m.cfg.BackupRepositories = true
	if err := m.Provision(t.Context(), server, 1<<20); !errors.Is(err, ErrInvalidArgument) {
		t.Fatal("repository manager accepted server", err)
	}
	if err := m.check(repo, 1<<20); err != nil {
		t.Fatal(err)
	}
	provisioned(t, m, k, rows, repo)
	if m.Dir(repo) == "" || m.Dir(server) != "" {
		t.Fatal("root namespace crossed")
	}
	if err := m.Deprovision(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
}
