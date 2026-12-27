package servers_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Task: TASK-0641. The deletion of an account locks the servers of its
// memberships, then the user row, and deletes that row last. Its foreign keys
// reach rows of other modules then: the import previews of the user are
// deleted with it, its transfers lose their requester. A transaction that
// holds such a row must not wait for one of these servers or for the user.

const (
	serversOfEgg  = "-- name: ServersOfEggForUpdate "
	lockPreview   = "-- name: LockPreview "
	insertPreview = "-- name: InsertPreview "
	lockQuotaRow  = "-- name: LockQuotaRow "
)

func deleteAccount(p *paneltest.Panel, user paneltest.User) error {
	return p.App.Auth.Admin().Delete(context.Background(), auth.SystemAdmin(), user.ID)
}

// pausedEggs is the panel's eggs service with its first query that contains
// part held back until release closes (pausedService).
func pausedEggs(t *testing.T, p *paneltest.Panel, part string) (s *eggs.Service, ready <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	at, open := make(chan struct{}), make(chan struct{})
	var seen atomic.Int64
	deps := p.App.Eggs.Deps
	deps.Pool = p.TracedPool(func(sql string) {
		if strings.Contains(sql, part) && seen.Add(1) == 1 {
			close(at)
			<-open
		}
	})
	s, err := eggs.NewService(deps)
	if err != nil {
		t.Fatal(err)
	}
	s.SetServers(p.App.Servers)
	return s, at, open
}

// The confirmation of an import replaces an egg, so it locks the servers of
// the egg. The confirming admin is a member of one of them.
// Task: TASK-0641 AC-01
func TestImportConfirmVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		gone        bool // the deletion is first, and the preview goes with the account
	}{
		{"before the servers", serversOfEgg, true},
		{"before the preview", lockPreview, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			srvs := []string{w.newServer(), w.newServer()}
			user := w.p.CreateUser("second", true)
			w.member(srvs[1], user)
			subj := authz.Subject{UserID: user.ID, RootAdmin: true}
			p, err := w.p.App.Eggs.ImportContent(t.Context(), subj, []byte(importSource))
			if err != nil || p.Definition == nil || p.SourceUUID == nil {
				t.Fatalf("preview: %+v, %v", p, err)
			}
			s, ready, release := pausedEggs(t, w.p, tc.pause)
			version := int64(1)
			errConfirm, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, _, err := s.Confirm(context.Background(), subj, p.ID, eggs.ConfirmInput{TargetEggID: &w.eggA, ExpectedVersion: &version})
					return err
				},
				func() error { return deleteAccount(w.p, user) })
			if errDelete != nil {
				t.Fatalf("account deletion: %v (confirmation: %v)", errDelete, errConfirm)
			}
			imported := 1
			if tc.gone {
				imported = 0
				if problem.CodeOf(errConfirm) != apierrors.NotFound {
					t.Errorf("confirmation without its preview: %v, want %s", errConfirm, apierrors.NotFound)
				}
			} else if errConfirm != nil {
				t.Errorf("confirmation: %v", errConfirm)
			}
			if n := w.count("SELECT count(*) FROM eggs.eggs WHERE id = $1 AND source_uuid = $2", w.eggA, *p.SourceUUID); n != imported {
				t.Errorf("%d eggs with the source UUID of the import, want %d", n, imported)
			}
			if n := w.count("SELECT count(*) FROM eggs.import_previews"); n != 0 {
				t.Errorf("%d previews left, want 0", n)
			}
		})
	}
}

// A new preview refers to the user and counts under the quota row of the user,
// which the deletion of the account deletes after the user.
// Task: TASK-0641 AC-01
func TestImportPreviewVersusAccountDeletionLockOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pause string
		gone        bool // the deletion is first, so there is no user to refer to
	}{
		{"before the preview", insertPreview, true},
		{"before the quota row", lockQuotaRow, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newMW(t)
			user := w.p.CreateUser("second", true)
			subj := authz.Subject{UserID: user.ID, RootAdmin: true}
			// The quota row exists since the first preview.
			if _, err := w.p.App.Eggs.ImportContent(t.Context(), subj, []byte(importSource)); err != nil {
				t.Fatal(err)
			}
			s, ready, release := pausedEggs(t, w.p, tc.pause)
			errPreview, errDelete := raceNodeLock(t, w.p, ready, release,
				func() error {
					_, err := s.ImportContent(context.Background(), subj, []byte(importSource))
					return err
				},
				func() error { return deleteAccount(w.p, user) })
			if errDelete != nil || (errPreview != nil) != tc.gone {
				t.Fatalf("preview: %v, account deletion: %v", errPreview, errDelete)
			}
			if n := w.count("SELECT count(*) FROM eggs.import_previews") + w.count("SELECT count(*) FROM eggs.import_quota"); n != 0 {
				t.Errorf("%d previews and quota rows left, want 0", n)
			}
		})
	}
}
