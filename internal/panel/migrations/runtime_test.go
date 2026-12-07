package migrations_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/halvo/halvo/internal/panel/migrations"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

var roleCounter atomic.Int64

// TASK-0068 R6 (SPEC-0008 D62): GrantRuntime refuses a runtime login that
// reaches halvo_activity_owner, or an inherited or ADMIN halvo_maintenance
// membership, through an intermediate role, not only by a direct grant.
// Each case uses its own login: roles are cluster-wide.
func TestGrantRuntimeRefusesIndirectMembership(t *testing.T) {
	ctx := context.Background()
	_, ownerURL := paneltest.TwoLoginDatabaseURL(t)
	owner := paneltest.PoolFor(t, ownerURL)
	exec := func(stmt string) {
		t.Helper()
		if _, err := owner.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	for _, c := range []struct {
		name  string
		grant func(mid, login string) []string
		ok    bool
	}{
		{"set-only maintenance through a role", func(mid, login string) []string {
			return []string{"GRANT halvo_maintenance TO " + mid + " WITH INHERIT FALSE, SET TRUE", "GRANT " + mid + " TO " + login + " WITH INHERIT TRUE"}
		}, true},
		{"owner role through a role", func(mid, login string) []string {
			return []string{"GRANT halvo_activity_owner TO " + mid + " WITH INHERIT FALSE, SET TRUE", "GRANT " + mid + " TO " + login + " WITH INHERIT FALSE, SET TRUE"}
		}, false},
		{"inherited maintenance through a role", func(mid, login string) []string {
			return []string{"GRANT halvo_maintenance TO " + mid + " WITH INHERIT TRUE", "GRANT " + mid + " TO " + login + " WITH INHERIT TRUE"}
		}, false},
		{"ADMIN on the role that inherits maintenance", func(mid, login string) []string {
			// Review L1: the login can grant mid to itself WITH INHERIT.
			return []string{"GRANT halvo_maintenance TO " + mid + " WITH INHERIT TRUE", "GRANT " + mid + " TO " + login + " WITH ADMIN TRUE, INHERIT FALSE, SET FALSE"}
		}, false},
		{"maintenance ADMIN through a set-only role", func(mid, login string) []string {
			return []string{"GRANT halvo_maintenance TO " + mid + " WITH ADMIN TRUE, INHERIT FALSE", "GRANT " + mid + " TO " + login + " WITH INHERIT FALSE, SET TRUE"}
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := roleCounter.Add(1)
			login := fmt.Sprintf("halvo_r6_login_%d_%d", os.Getpid(), n)
			mid := fmt.Sprintf("halvo_r6_mid_%d_%d", os.Getpid(), n)
			exec("CREATE ROLE " + login + " LOGIN NOSUPERUSER NOINHERIT")
			exec("CREATE ROLE " + mid + " NOLOGIN NOSUPERUSER")
			t.Cleanup(func() {
				for _, stmt := range []string{"DROP OWNED BY " + login, "DROP ROLE " + login, "DROP ROLE " + mid} {
					_, _ = owner.Exec(context.Background(), stmt)
				}
			})
			for _, stmt := range c.grant(mid, login) {
				exec(stmt)
			}
			err := migrations.GrantRuntime(ctx, owner, login)
			if c.ok && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.ok && (err == nil || !strings.Contains(err.Error(), "through another role")) {
				t.Fatalf("accepted an indirect membership: %v", err)
			}
		})
	}
}
