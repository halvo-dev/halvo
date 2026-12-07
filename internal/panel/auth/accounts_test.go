package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/secret"
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,31}$`)

// SPEC-0005 D17 and D73: the username base keeps [a-z0-9_.-] of the local
// part, strips leading characters outside [a-z0-9], pads to 3 and cuts to
// 27, so base + "-" + 4 suffix characters always matches the pattern.
func TestUsernameBase(t *testing.T) {
	cases := map[string]string{
		"alice@example.test":                     "alice",
		"new.person+tag@example.test":            "new.persontag",
		"..__a@example.test":                     "a00",
		"ab@example.test":                        "ab0",
		"-._@example.test":                       "000",
		"äöü.x-y@example.test":                   "x-y",
		"0123456789abcdefghijklmnopqrstuvwxyz@x": "0123456789abcdefghijklmnopq",
		"@x":                                     "000",
	}
	for email, want := range cases {
		if got := auth.UsernameBase(email); got != want {
			t.Errorf("%q: %q, want %q", email, got, want)
		}
		if u := auth.UsernameBase(email) + "-abcd"; !usernameRE.MatchString(u) {
			t.Errorf("%q: username %q does not match the pattern", email, u)
		}
	}
	for _, local := range []string{"", "_", ".", strings.Repeat("-", 40), strings.Repeat("a.", 40), "ß", "日本", "a\x00b"} {
		if u := auth.UsernameBase(local+"@x") + "-zz27"; !usernameRE.MatchString(u) {
			t.Errorf("%q: username %q does not match the pattern", local, u)
		}
	}
}

func inTx(t *testing.T, p *paneltest.Panel, fn func(tx pgx.Tx) error) error {
	t.Helper()
	return db.InTx(context.Background(), p.Pool, fn)
}

func findOrCreate(t *testing.T, p *paneltest.Panel, email string) (string, bool, error) {
	t.Helper()
	var id string
	var created bool
	err := inTx(t, p, func(tx pgx.Tx) error {
		var err error
		id, created, err = p.App.Auth.FindOrCreateByEmail(context.Background(), tx, email)
		return err
	})
	return id, created, err
}

// SPEC-0005 AC-05 (D17): find-or-create returns an existing account, or
// creates a passwordless setup_pending one with the username scheme; a
// username collision is retried with a new suffix; two concurrent invites
// of the same unknown email end with one account.
// AC: SPEC-0005 AC-05
func TestFindOrCreateByEmail(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	known := p.CreateUser("known", false)
	if id, created, err := findOrCreate(t, p, " KNOWN@example.test "); err != nil || created || id != known.ID {
		t.Fatalf("existing: %s %v %v", id, created, err)
	}
	if _, err := p.App.Auth.CreateUser(context.Background(), "collide-aaaa", "taken@example.test", secret.New("a long enough password here"), false); err != nil {
		t.Fatal(err)
	}
	suffixes := []string{"aaaa", "aaaa", "bbbb"}
	var mu sync.Mutex
	auth.SetSuffixSource(p.App.Auth, func() string {
		mu.Lock()
		defer mu.Unlock()
		s := suffixes[0]
		if len(suffixes) > 1 {
			suffixes = suffixes[1:]
		}
		return s
	})
	id, created, err := findOrCreate(t, p, "Collide@Example.test")
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	var username, email string
	var hash *string
	var pending bool
	if err := p.Pool.QueryRow(context.Background(), "SELECT username, email, password_hash, setup_pending FROM auth.users WHERE id = $1", id).Scan(&username, &email, &hash, &pending); err != nil {
		t.Fatal(err)
	}
	if username != "collide-bbbb" || email != "collide@example.test" || hash != nil || !pending {
		t.Fatalf("account %s %s %v %v", username, email, hash, pending)
	}
	if again, created, err := findOrCreate(t, p, "collide@example.test"); err != nil || created || again != id {
		t.Fatalf("second find: %s %v %v", again, created, err)
	}
	auth.SetSuffixSource(p.App.Auth, nil)

	// Every suffix collides: the attempts are bounded.
	auth.SetSuffixSource(p.App.Auth, func() string { return "aaaa" })
	if _, _, err := findOrCreate(t, p, "collide.other@example.test"); err != nil {
		t.Fatal(err) // takes collide.other-aaaa
	}
	if _, _, err := findOrCreate(t, p, "collide.other@another.test"); err == nil || problem.CodeOf(err) != apierrors.Internal {
		t.Fatalf("bounded retries: %v", err)
	}
	auth.SetSuffixSource(p.App.Auth, nil)

	// Two transactions inviting the same unknown email: one inserts, the
	// other waits for it and then finds it.
	results := make(chan [2]any, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			id, created, err := findOrCreate(t, p, "race@example.test")
			if err != nil {
				results <- [2]any{"", err}
				return
			}
			results <- [2]any{id, created}
		}()
	}
	close(start)
	r1, r2 := <-results, <-results
	if r1[0] == "" || r1[0] != r2[0] || r1[1] == r2[1] {
		t.Fatalf("race results %v %v", r1, r2)
	}

	// Invalid emails are 422 at /email.
	for _, e := range []string{"", "no-at", "a b@example.test", "@x", "x@"} {
		_, _, err := findOrCreate(t, p, e)
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.ValidationFailed || len(pe.Fields) != 1 || pe.Fields[0].Pointer != "/email" {
			t.Fatalf("%q: %v", e, err)
		}
	}
}

// recordingHasher records the PHC strings passwords are verified against.
type recordingHasher struct {
	mu       sync.Mutex
	verified []string
}

func (h *recordingHasher) Hash(p secret.Secret) (string, error) { return auth.Argon2id{}.Hash(p) }

func (h *recordingHasher) Verify(p secret.Secret, phc string) (bool, error) {
	h.mu.Lock()
	h.verified = append(h.verified, phc)
	h.mu.Unlock()
	return auth.Argon2id{}.Verify(p, phc)
}

func (h *recordingHasher) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.verified
	h.verified = nil
	return out
}

// SPEC-0005 AC-05 and § Behavior 4.3 (T-B06): a passwordless account
// cannot log in; the login takes the unknown-user path (one verification
// against the dummy hash, both lockout counters) and answers
// invalid_credentials; SFTP and a password change behave the same.
// AC: SPEC-0005 AC-05
func TestPasswordlessLogin(t *testing.T) {
	h := &recordingHasher{}
	p := paneltest.New(t, paneltest.Options{Hasher: h})
	dummy := auth.DummyHash(p.App.Auth)
	id, _, err := findOrCreate(t, p, "invited@example.test")
	if err != nil {
		t.Fatal(err)
	}
	var username string
	_ = p.Pool.QueryRow(context.Background(), "SELECT username FROM auth.users WHERE id = $1", id).Scan(&username)
	login := func(identifier string) paneltest.Response {
		return p.Do(paneltest.Request{Method: http.MethodPost, Path: "/api/client/auth/login", Body: map[string]string{"identifier": identifier, "password": "any password of fifteen chars"}})
	}
	unknown := login("nobody-at-all")
	h.take()
	for _, ident := range []string{username, "invited@example.test"} {
		res := login(ident)
		if res.Status != unknown.Status || res.Code() != string(apierrors.InvalidCredentials) || string(res.Body) != string(unknown.Body) {
			t.Fatalf("login %s: %d %s (unknown user: %d %s)", ident, res.Status, res.Body, unknown.Status, unknown.Body)
		}
		if v := h.take(); !slices.Equal(v, []string{dummy}) {
			t.Fatalf("login %s verified against %d hashes, not the dummy once", ident, len(v))
		}
	}
	var failures int
	if err := p.Pool.QueryRow(context.Background(), "SELECT count(*) FROM auth.login_counters WHERE kind = 'identifier' AND failures = 1").Scan(&failures); err != nil || failures != 3 {
		t.Fatalf("identifier counters with one failure: %d %v", failures, err)
	}
	_, err = p.App.Auth.AuthenticateSftp(context.Background(), auth.SftpInput{Username: username, Password: secret.New("any password of fifteen chars"), ClientIP: netip.MustParseAddr("192.0.2.20")},
		func(context.Context, pgx.Tx, auth.SftpUser) error { return nil })
	if !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("sftp: %v", err)
	}
	if v := h.take(); !slices.Equal(v, []string{dummy}) {
		t.Fatal("sftp of a passwordless account did not verify the dummy hash")
	}
}

// SPEC-0005 AC-09 (D17): SetPassword sets the hash, clears setup_pending,
// bumps auth_version, deletes the user's sessions and records one user
// revocation; the account can log in afterwards.
// AC: SPEC-0005 AC-09
func TestSetPassword(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	p.EnrollNode("node-a")
	id, _, err := findOrCreate(t, p, "invited@example.test")
	if err != nil {
		t.Fatal(err)
	}
	const pw = "the first password of the invited"
	if err := p.App.Auth.SetPassword(ctx, " Invited@Example.test", secret.New(pw)); err != nil {
		t.Fatal(err)
	}
	var av int64
	var pending bool
	var hash *string
	if err := p.Pool.QueryRow(ctx, "SELECT auth_version, setup_pending, password_hash FROM auth.users WHERE id = $1", id).Scan(&av, &pending, &hash); err != nil {
		t.Fatal(err)
	}
	if av != 2 || pending || hash == nil || !strings.HasPrefix(*hash, "$argon2id$") {
		t.Fatalf("after set: av %d pending %v", av, pending)
	}
	var kind string
	var entryAV int64
	if err := p.Pool.QueryRow(ctx, "SELECT kind, auth_version FROM authz.revocation_log WHERE user_id = $1", id).Scan(&kind, &entryAV); err != nil || kind != "user" || entryAV != 2 {
		t.Fatalf("revocation %s %d %v", kind, entryAV, err)
	}
	var commands int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM authz.revocation_commands").Scan(&commands)
	if commands != 1 {
		t.Fatalf("%d revocation commands, want one per enrolled node", commands)
	}
	var username string
	_ = p.Pool.QueryRow(ctx, "SELECT username FROM auth.users WHERE id = $1", id).Scan(&username)
	u := paneltest.User{ID: id, Username: username, Password: pw}
	cookie := p.Login(u)

	// A second SetPassword ends the session it had.
	if err := p.App.Auth.SetPassword(ctx, "invited@example.test", secret.New("the second password of the invited")); err != nil {
		t.Fatal(err)
	}
	if res := p.Do(paneltest.Request{Method: http.MethodGet, Path: "/api/client/auth/session", Cookie: cookie}); res.Status != http.StatusUnauthorized {
		t.Fatalf("old session after set-password: %d", res.Status)
	}
	if err := p.App.Auth.SetPassword(ctx, "nobody@example.test", secret.New(pw)); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("unknown email: %v", err)
	}
	if err := p.App.Auth.SetPassword(ctx, "invited@example.test", secret.New("short")); !errors.Is(err, auth.ErrPasswordPolicy) {
		t.Fatalf("weak password: %v", err)
	}
	bare, err := auth.NewService(p.Pool, p.Clock, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := bare.SetPassword(ctx, "invited@example.test", secret.New(pw)); err == nil {
		t.Fatal("SetPassword without a revoker succeeded")
	}
}

// SPEC-0005 AC-09 (D23): prefix search on username and email (LIKE
// wildcards literal), a one-character query refused, keyset pagination,
// setup_pending returned.
// AC: SPEC-0005 AC-09
func TestDirectory(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	alice := p.CreateUser("alice", false)
	alfred := p.CreateUser("alfred", true)
	p.CreateUser("bob", false)
	under, err := p.App.Auth.CreateUser(ctx, "al_x", "zed@example.test", secret.New("a long enough password here"), false)
	if err != nil {
		t.Fatal(err)
	}
	invited, _, err := findOrCreate(t, p, "alpha.invite@example.test")
	if err != nil {
		t.Fatal(err)
	}
	ids := func(us []auth.DirectoryUser) []string {
		var out []string
		for _, u := range us {
			out = append(out, u.ID)
		}
		return out
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }

	got, next, err := p.App.Auth.Directory(ctx, " AL ", "", 0)
	if err != nil || next != "" {
		t.Fatalf("query al: %v %q", err, next)
	}
	if !slices.Equal(ids(got), sorted(alice.ID, alfred.ID, under.ID, invited)) {
		t.Fatalf("al: %v", ids(got))
	}
	for _, u := range got {
		if u.ID == invited && (!u.SetupPending || u.RootAdmin) || u.ID == alfred.ID && (!u.RootAdmin || u.SetupPending) || u.CreatedAt.IsZero() || u.Email == "" || u.Username == "" {
			t.Fatalf("entry %+v", u)
		}
	}
	// "_" is literal, not a wildcard; email prefixes match too.
	if got, _, _ := p.App.Auth.Directory(ctx, "al_", "", 0); !slices.Equal(ids(got), []string{under.ID}) {
		t.Fatalf("al_: %v", ids(got))
	}
	if got, _, _ := p.App.Auth.Directory(ctx, "ze", "", 0); !slices.Equal(ids(got), []string{under.ID}) {
		t.Fatalf("ze: %v", ids(got))
	}
	if got, _, _ := p.App.Auth.Directory(ctx, "a%", "", 0); len(got) != 0 {
		t.Fatalf("a%%: %v", ids(got))
	}
	// Pagination over the whole directory.
	var all []string
	cursor := ""
	for range 10 {
		page, n, err := p.App.Auth.Directory(ctx, "", cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, ids(page)...)
		if n == "" {
			break
		}
		cursor = n
	}
	var total int
	_ = p.Pool.QueryRow(ctx, "SELECT count(*) FROM auth.users").Scan(&total)
	if len(all) != total || !slices.IsSorted(all) {
		t.Fatalf("paged %d of %d users: %v", len(all), total, all)
	}
	for _, c := range []struct {
		query, cursor string
		limit         int
		pointer       string
	}{
		{"a", "", 0, "/query"},
		{strings.Repeat("a", 255), "", 0, "/query"},
		{"al", "not-a-cursor", 0, "/cursor"},
		{"al", "", 101, "/limit"},
		{"al", "", -1, "/limit"},
	} {
		_, _, err := p.App.Auth.Directory(ctx, c.query, c.cursor, c.limit)
		var pe *problem.Error
		if !errors.As(err, &pe) || pe.Code != apierrors.ValidationFailed || len(pe.Fields) != 1 || pe.Fields[0].Pointer != c.pointer {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}
