package authz_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/halvo/halvo/gen/activity"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/auth/authfake"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0008 AC-09 (parity E1, D6, D17, D57): subuser create, update and
// delete record server:subuser.create|update|delete in the write's
// transaction with the server, the member's user and the membership as
// subjects and the request's origin; a root admin on a server it does not
// own is marked is_admin; a no-op update records nothing; a rolled back
// write leaves no event and no mail. A subuser add for an unknown email
// records with WithoutMail() and queues account_setup (server name and
// permission count, never the token) whose token sets the account up; an
// existing account gets no account_setup mail and keeps the event's mail.
// AC: SPEC-0008 AC-09
func TestSubuserEvents(t *testing.T) {
	w := newSWorld(t)
	rec, m := authfake.Install(w.p)
	w.s.SetRecorder(rec)
	ip := netip.MustParseAddr("2001:db8::7")
	ctx := authz.WithClient(context.Background(), authz.Client{IP: ip, UserAgent: "halvo-test/1\x00\x01"})
	create := func(actor authz.Subject, email string, perms ...permissions.Permission) authz.Subuser {
		t.Helper()
		var out authz.Subuser
		if err := w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
			var err error
			out, err = w.s.Create(ctx, tx, actor, w.res(), authz.SubuserInput{ServerID: w.serverID, Email: email, Permissions: strs(perms...)})
			return err
		}); err != nil {
			t.Fatalf("create %s: %v", email, err)
		}
		return out
	}
	known := w.p.CreateUser("known", false)
	existing := create(subj(w.owner), known.Email, permissions.ServerConsoleRead, permissions.ServerFilesRead)
	invited := create(subj(w.root), "invited.person@example.test", permissions.ServerConsoleRead)

	ev := rec.Events(t, activity.ServerSubuserCreate)
	if len(ev) != 2 {
		t.Fatalf("%d server:subuser.create events", len(ev))
	}
	for i, c := range []struct {
		sub     authz.Subuser
		actor   string
		admin   bool
		count   string
		noMail  bool
		comment string
	}{
		{existing, w.owner.ID, false, "2", false, "existing account, owner"},
		{invited, w.root.ID, true, "1", true, "new account, root admin on a foreign server"},
	} {
		e := ev[i]
		if e.Subject("server") != w.serverID || e.Subject("user") != c.sub.UserID || e.Subject("subuser") != c.sub.ID ||
			e.ServerID == nil || *e.ServerID != w.serverID || e.Actor.ID == nil || *e.Actor.ID != c.actor || e.Actor.IsAdmin != c.admin ||
			e.MailSuppressed != c.noMail || jsonNumber(e.Properties["permission_count"]) != c.count {
			t.Fatalf("%s: %s (mail suppressed %v)", c.comment, e.Raw, e.MailSuppressed)
		}
		if e.IP == nil || *e.IP != ip.String() || e.UserAgent == nil || *e.UserAgent != "halvo-test/1" {
			t.Fatalf("%s: origin %v %v", c.comment, e.IP, e.UserAgent)
		}
	}
	mails := m.Mails(t, auth.TemplateAccountSetup)
	if len(mails) != 1 || mails[0].UserID != invited.UserID || mails[0].Address != "invited.person@example.test" ||
		mails[0].Data["server_name"] == nil || jsonNumber(mails[0].Data["permission_count"]) != "1" || len(mails[0].Data) != 2 {
		t.Fatalf("account_setup mails %+v", mails)
	}
	for _, e := range rec.Events(t, "") {
		if mails[0].Token.Len() == 0 || containsToken(e.Raw, mails[0].Token) {
			t.Fatalf("the setup token reached an event: %s", e.Raw)
		}
	}
	if err := w.p.App.Auth.SetupAccount(context.Background(), mails[0].Token,
		secret.New("the first passphrase of an invited subuser"), auth.Client{IP: ip}); err != nil {
		t.Fatalf("setup with the subuser invite token: %v", err)
	}

	// Update: a change records the added and removed counts; a no-op
	// update records nothing.
	update := func(id string, perms ...permissions.Permission) {
		t.Helper()
		if err := w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
			_, err := w.s.Update(ctx, tx, subj(w.owner), w.res(), id, strs(perms...))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	update(existing.ID, permissions.ServerConsoleRead, permissions.ServerFilesRead)
	if n := len(rec.Events(t, activity.ServerSubuserUpdate)); n != 0 {
		t.Fatalf("a no-op update recorded %d events", n)
	}
	update(existing.ID, permissions.ServerConsoleRead, permissions.ServerConsoleCommand, permissions.ServerFilesCreate)
	up := rec.Events(t, activity.ServerSubuserUpdate)
	if len(up) != 1 || up[0].Subject("subuser") != existing.ID || up[0].Subject("user") != known.ID ||
		jsonNumber(up[0].Properties["added_count"]) != "2" || jsonNumber(up[0].Properties["removed_count"]) != "1" {
		t.Fatalf("server:subuser.update %+v", up)
	}

	// Rollback: neither the event nor the setup mail of a new account
	// survives a failed transaction.
	forced := errors.New("forced failure")
	err := w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
		if _, err := w.s.Create(ctx, tx, subj(w.owner), w.res(), authz.SubuserInput{ServerID: w.serverID, Email: "rolled.back@example.test"}); err != nil {
			return err
		}
		return forced
	})
	if !errors.Is(err, forced) {
		t.Fatal(err)
	}
	if n, k := len(rec.Events(t, activity.ServerSubuserCreate)), len(m.Mails(t, auth.TemplateAccountSetup)); n != 2 || k != 1 {
		t.Fatalf("rolled back create left %d events, %d mails", n, k)
	}

	// Delete by the owner and leave by the member.
	if err := w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
		return w.s.Delete(ctx, tx, subj(w.owner), w.res(), existing.ID)
	}); err != nil {
		t.Fatal(err)
	}
	invitedUser := subj(w.owner)
	invitedUser.UserID, invitedUser.RootAdmin = invited.UserID, false
	if err := w.tx(ctx, w.serverID, func(tx pgx.Tx) error {
		return w.s.Delete(ctx, tx, invitedUser, w.res(), invited.ID)
	}); err != nil {
		t.Fatal(err)
	}
	del := rec.Events(t, activity.ServerSubuserDelete)
	if len(del) != 2 || del[0].Subject("subuser") != existing.ID || *del[0].Actor.ID != w.owner.ID ||
		del[1].Subject("subuser") != invited.ID || *del[1].Actor.ID != invited.UserID || del[1].Actor.IsAdmin || del[0].MailSuppressed {
		t.Fatalf("server:subuser.delete %+v", del)
	}
}

// jsonNumber renders a decoded JSON number (float64) for comparison.
func jsonNumber(v any) string { return fmt.Sprint(v) }

func containsToken(raw string, tok secret.Secret) bool { return strings.Contains(raw, tok.Reveal()) }
