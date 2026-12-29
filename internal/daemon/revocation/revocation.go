// Package revocation is the daemon side of S-03 (SPEC-0003 § 6, D15, D27,
// D28, D42, D47): the durable watermark of the highest applied auth_version
// per user and grant_generation per server, the processed revocation cursor,
// the freshness of that state, and the registry of every live session
// (File API request, console connection, SFTP session, file operation).
//
// Rules: a session is registered first and checked second (register-then-
// check); a revocation is committed and raised in memory first and the
// registry scanned second (raise-then-scan), so no interleaving lets a
// revoked credential through. Versions are compared, never times (D47).
package revocation

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/daemon/store"
)

// Errors a session is closed with; they carry the catalog code.
var (
	// ErrRevoked: the credential is older than the watermark (session_revoked).
	ErrRevoked = codeError("session_revoked")
	// ErrStale: the node cannot confirm authorizations (authorization_unavailable).
	ErrStale = codeError("authorization_unavailable")
	// ErrRestoring closes current sessions without revoking later connections.
	ErrRestoring = codeError("server_restoring")
)

type codeError string

func (e codeError) Error() string { return string(e) }
func (e codeError) Code() string  { return string(e) }

// Bounds of § Limits and D27.
const (
	// Grace is how long the state stays fresh after NodeLink disconnects
	// (lease 60 s + grace 60 s).
	Grace = 120 * time.Second
	// GapTimeout is how long a gap below the max seen seq may persist before
	// the daemon reconnects to catch up (D42). A gap alone never closes a
	// session: server-scoped entries of other nodes are not pushed to this
	// one, so a gap is expected; only a gap that no catch-up closes within
	// Grace makes the state not fresh.
	GapTimeout = 60 * time.Second
	// LeaseInterval is the authorization lease of long-running sessions.
	LeaseInterval = 60 * time.Second
)

// Session is one registered credential. Close must not block: it cancels the
// session's work (within 1 s of a matching revocation, § 6.5).
type Session struct {
	UserID          string
	ServerID        string
	AuthVersion     uint64
	GrantGeneration uint64
	// IgnoreStale keeps the session open when the state is not fresh (the
	// console keeps the M1 behavior, D27 (4)); revocations still close it, and
	// so does a log that starts again (Restart).
	IgnoreStale bool
	Close       func(reason error)
}

type entry struct {
	s      Session
	closed bool
}

// Store is the durable part (internal/daemon/store).
type Store interface {
	Watermark(ctx context.Context) (store.Watermark, error)
	ApplyRevocations(ctx context.Context, entries []store.RevocationEntry, head uint64, done *store.Command, now time.Time) (uint64, uint64, error)
	ApplyRevocationCommands(ctx context.Context, commands []*store.Command, now time.Time) ([]*store.Command, uint64, uint64, error)
	RestartRevocations(ctx context.Context) error
	PanelRestored(ctx context.Context) error
	FinishRevocationRestart(ctx context.Context) error
}

// Authority is the node's revocation state and session registry.
type Authority struct {
	store  Store
	logger *slog.Logger
	// Hook pauses at named points in tests ("registered": after a session
	// is registered and before its first check).
	Hook func(point string)
	// Reconnect is called when a gap older than GapTimeout makes the state
	// not fresh (the link then reconnects and catches up, D42).
	Reconnect func()

	applyMu sync.Mutex // serializes durable applies with their scans
	mu      sync.Mutex
	users   map[string]uint64
	servers map[string]uint64
	cursor  uint64
	maxSeen uint64
	// restarted: the log started again, and the versions of the panel are not
	// applied yet. Nobody gets in then, also no console (durable, Restart).
	restarted bool

	helloApplied   bool
	connected      bool
	disconnectedAt time.Time
	gapSince       time.Time
	staleTimer     *time.Timer
	gapTimer       *time.Timer

	sessions map[*entry]struct{}
	// closedServers are servers whose sessions were closed for their
	// deletion (SPEC-0005 D47 (2), S-03): their sessions fail every check.
	closedServers map[string]bool
}

// New loads the durable watermark. The state is not fresh until the first
// Hello is applied (§ Setup).
func New(ctx context.Context, s Store, logger *slog.Logger) (*Authority, error) {
	if logger == nil {
		logger = slog.Default()
	}
	w, err := s.Watermark(ctx)
	if err != nil {
		return nil, err
	}
	a := &Authority{store: s, logger: logger, users: w.Users, servers: w.Servers, cursor: w.Cursor, maxSeen: w.MaxSeen, restarted: w.Restarted, sessions: map[*entry]struct{}{}}
	if a.cursor < a.maxSeen {
		a.gapSince = time.Now()
	}
	return a, nil
}

// Cursor is the processed cursor sent in HelloRequest.revocation_cursor.
func (a *Authority) Cursor() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cursor
}

// Ahead reports whether the node has entries that are not in a revocation log
// with this head. Then the panel was restored from an older dump: an entry
// reaches a node only after the panel has committed it.
func (a *Authority) Ahead(head uint64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return max(a.cursor, a.maxSeen) > head
}

// Versions reports whether the node has a version of any user or server.
func (a *Authority) Versions() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.users)+len(a.servers) > 0
}

// Watermark returns the applied versions of a user and a server.
func (a *Authority) Watermark(userID, serverID string) (authVersion, grantGeneration uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.users[userID], a.servers[serverID]
}

// Fresh reports the freshness of D27/D42.
func (a *Authority) Fresh() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.freshLocked(time.Now())
}

func (a *Authority) freshLocked(now time.Time) bool {
	if !a.helloApplied {
		return false
	}
	if !a.connected && now.Sub(a.disconnectedAt) >= Grace {
		return false
	}
	if !a.gapSince.IsZero() && now.Sub(a.gapSince) >= Grace {
		return false
	}
	return true
}

func (a *Authority) revokedLocked(s Session) bool {
	if a.closedServers[s.ServerID] {
		return true
	}
	if v, ok := a.users[s.UserID]; ok && s.AuthVersion < v {
		return true
	}
	if v, ok := a.servers[s.ServerID]; ok && s.GrantGeneration < v {
		return true
	}
	return false
}

// check returns nil, ErrRevoked or ErrStale for s; the caller holds a.mu.
func (a *Authority) checkLocked(s Session, now time.Time) error {
	if a.revokedLocked(s) {
		return ErrRevoked
	}
	if a.restarted || !s.IgnoreStale && !a.freshLocked(now) {
		return ErrStale
	}
	return nil
}

// Check returns nil, ErrRevoked or ErrStale.
func (a *Authority) Check(s Session) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.checkLocked(s, time.Now())
}

// Register adds s to the registry. Callers check it afterwards (and the
// registry closes it on a later matching revocation or staleness).
// unregister is idempotent.
func (a *Authority) Register(s Session) (unregister func()) {
	e := &entry{s: s}
	a.mu.Lock()
	a.sessions[e] = struct{}{}
	a.mu.Unlock()
	if a.Hook != nil {
		a.Hook("registered")
	}
	return func() {
		a.mu.Lock()
		delete(a.sessions, e)
		a.mu.Unlock()
	}
}

// CloseServer closes every registered session of serverID with ErrRevoked,
// also without a revocation entry, and makes every later check of a session
// of that server fail (the deletion's drained phase, SPEC-0005 D47 (2),
// S-03). It is in memory: a deletion resumed after a restart calls it again
// before anything else of the server runs. Close runs outside the lock.
func (a *Authority) CloseServer(serverID string) {
	var closing []*entry
	a.mu.Lock()
	if a.closedServers == nil {
		a.closedServers = map[string]bool{}
	}
	a.closedServers[serverID] = true
	for e := range a.sessions {
		if e.s.ServerID == serverID && !e.closed {
			e.closed = true
			closing = append(closing, e)
		}
	}
	a.mu.Unlock()
	for _, e := range closing {
		if e.s.Close != nil {
			e.s.Close(ErrRevoked)
		}
	}
}

// DrainServer closes current data and SFTP sessions without revoking future
// connections. Console readers (IgnoreStale) remain connected during restore.
func (a *Authority) DrainServer(serverID string) {
	var closing []*entry
	a.mu.Lock()
	for e := range a.sessions {
		if e.s.ServerID == serverID && !e.s.IgnoreStale && !e.closed {
			e.closed = true
			closing = append(closing, e)
		}
	}
	a.mu.Unlock()
	for _, e := range closing {
		if e.s.Close != nil {
			e.s.Close(ErrRestoring)
		}
	}
}

// ServerSessions counts the registered sessions of serverID (tests).
func (a *Authority) ServerSessions(serverID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for e := range a.sessions {
		if e.s.ServerID == serverID {
			n++
		}
	}
	return n
}

// Sessions returns the number of registered sessions (tests, leak checks).
func (a *Authority) Sessions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sessions)
}

// scan closes every registered session that fails its check. Close runs
// outside the lock.
func (a *Authority) scan() {
	now := time.Now()
	var closing []*entry
	var reasons []error
	a.mu.Lock()
	for e := range a.sessions {
		if e.closed {
			continue
		}
		if err := a.checkLocked(e.s, now); err != nil {
			e.closed = true
			closing = append(closing, e)
			reasons = append(reasons, err)
		}
	}
	a.mu.Unlock()
	for i, e := range closing {
		if e.s.Close != nil {
			e.s.Close(reasons[i])
		}
	}
}

// Apply durably applies revocation entries (a push, a Hello catch-up with its
// head, or a snapshot page with head on the last page) and the done record of
// a RevokeSessions command, then raises the in-memory watermark and closes
// every session below it (raise-then-scan).
func (a *Authority) Apply(ctx context.Context, entries []store.RevocationEntry, head uint64, done *store.Command) error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	now := time.Now()
	cursor, maxSeen, err := a.store.ApplyRevocations(ctx, entries, head, done, now)
	if err != nil {
		return err
	}
	a.raise(entries, cursor, maxSeen, now)
	return nil
}

// ApplyCommands journals RevokeSessions commands and raises the watermark in
// one transaction, then raises the in-memory watermark and scans
// (raise-then-scan). Entries are coalesced (highest version per user and per
// server). It returns each command's journal record, in input order.
func (a *Authority) ApplyCommands(ctx context.Context, commands []*store.Command) ([]*store.Command, error) {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	now := time.Now()
	records, cursor, maxSeen, err := a.store.ApplyRevocationCommands(ctx, commands, now)
	if err != nil {
		return nil, err
	}
	var entries []store.RevocationEntry
	for _, r := range records {
		if r.Revocation != nil {
			entries = append(entries, *r.Revocation)
		}
	}
	a.raise(entries, cursor, maxSeen, now)
	return records, nil
}

// Restart forgets the revocation log of a panel that was restored from an older
// dump (store.RestartRevocations). Every session ends, also a console: its
// versions are from the time after the dump, and the panel can use the same
// numbers again to revoke it. Until CaughtUp nobody gets in, also after a restart
// of halvod: the node has no versions, so it could not refuse what was revoked.
//
// A token from after the dump can have a higher version than the one with which
// the restored panel revokes again. Only versions are compared (D47), so the node
// accepts such a token until it expires (tokens.DataPathLifetime).
func (a *Authority) Restart(ctx context.Context) error {
	return a.restart(ctx, a.store.RestartRevocations)
}

// PanelRestored is Restart together with everything else that a node stores when
// its panel was restored (store.PanelRestored).
func (a *Authority) PanelRestored(ctx context.Context) error {
	return a.restart(ctx, a.store.PanelRestored)
}

func (a *Authority) restart(ctx context.Context, durable func(context.Context) error) error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if err := durable(ctx); err != nil {
		return err
	}
	var closing []*entry
	a.mu.Lock()
	clear(a.users)
	clear(a.servers)
	a.cursor, a.maxSeen, a.helloApplied, a.restarted = 0, 0, false, true
	a.updateGapLocked(time.Now())
	for e := range a.sessions {
		if !e.closed {
			e.closed = true
			closing = append(closing, e)
		}
	}
	a.mu.Unlock()
	for _, e := range closing {
		if e.s.Close != nil {
			e.s.Close(ErrStale)
		}
	}
	return nil
}

// CaughtUp records that the log of the panel is applied up to its head, or its
// snapshot in full. It ends what Restart, or a new enrollment, began.
func (a *Authority) CaughtUp(ctx context.Context) error {
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	a.mu.Lock()
	restarted := a.restarted
	a.mu.Unlock()
	if !restarted {
		return nil
	}
	if err := a.store.FinishRevocationRestart(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	a.restarted = false
	a.mu.Unlock()
	return nil
}

func (a *Authority) raise(entries []store.RevocationEntry, cursor, maxSeen uint64, now time.Time) {
	a.mu.Lock()
	for _, e := range entries {
		if e.UserID != "" {
			a.users[e.UserID] = max(a.users[e.UserID], e.AuthVersion)
		} else {
			a.servers[e.ServerID] = max(a.servers[e.ServerID], e.GrantGeneration)
		}
	}
	a.cursor, a.maxSeen = cursor, maxSeen
	a.updateGapLocked(now)
	a.mu.Unlock()
	a.scan()
}

// updateGapLocked starts or clears the gap timer (D42).
func (a *Authority) updateGapLocked(now time.Time) {
	if a.cursor >= a.maxSeen {
		a.gapSince = time.Time{}
		if a.gapTimer != nil {
			a.gapTimer.Stop()
			a.gapTimer = nil
		}
		return
	}
	if !a.gapSince.IsZero() {
		return
	}
	a.gapSince = now
	a.gapTimer = time.AfterFunc(GapTimeout, a.gapExpired)
}

// gapExpired: a gap older than GapTimeout triggers a reconnect, whose Hello
// catches up (or asks for a snapshot). Sessions stay open; if no catch-up
// closes the gap within Grace, the stale scan closes them.
func (a *Authority) gapExpired() {
	a.mu.Lock()
	since := a.gapSince
	gap := !since.IsZero() && time.Since(since) >= GapTimeout
	if gap {
		a.gapTimer = time.AfterFunc(Grace-time.Since(since), a.gapStale)
	}
	a.mu.Unlock()
	if !gap {
		return
	}
	a.logger.Warn("revocation log gap older than 60 s; reconnecting to catch up")
	if a.Reconnect != nil {
		a.Reconnect()
	}
}

// gapStale closes the sessions once a gap outlived the offline bound.
func (a *Authority) gapStale() {
	a.mu.Lock()
	stale := !a.gapSince.IsZero() && time.Since(a.gapSince) >= Grace
	a.mu.Unlock()
	if stale {
		a.logger.Warn("revocation log gap not caught up within the offline bound; authorizations are not fresh")
		a.scan()
	}
}

// HelloApplied marks the revocations of the current Hello (or snapshot) as
// applied and NodeLink as connected: the state is fresh again.
func (a *Authority) HelloApplied() {
	a.mu.Lock()
	a.helloApplied, a.connected = true, true
	if a.staleTimer != nil {
		a.staleTimer.Stop()
		a.staleTimer = nil
	}
	a.mu.Unlock()
}

// Disconnected records that NodeLink went down; lastContact is the last
// successful contact with the panel (Hello, or any received frame such as a
// heartbeat or ack), from which the offline bound is measured (D27 (3)).
// Grace after lastContact every session is closed with ErrStale and new
// ones are refused until the next Hello is applied.
func (a *Authority) Disconnected(lastContact time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.connected {
		return
	}
	if lastContact.IsZero() || lastContact.After(time.Now()) {
		lastContact = time.Now()
	}
	a.connected = false
	a.disconnectedAt = lastContact
	if a.staleTimer != nil {
		a.staleTimer.Stop()
	}
	a.staleTimer = time.AfterFunc(max(0, Grace-time.Since(lastContact)), a.scan)
}

// Run re-checks every session at the authorization lease interval (D27)
// until ctx ends. Watermark changes and freshness transitions close
// sessions at once; this loop is the lease backstop.
func (a *Authority) Run(ctx context.Context) {
	ticker := time.NewTicker(LeaseInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.scan()
		}
	}
}

// Close stops the timers.
func (a *Authority) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.staleTimer != nil {
		a.staleTimer.Stop()
	}
	if a.gapTimer != nil {
		a.gapTimer.Stop()
	}
}

// Validate checks a revocation entry (§ NodeLink rules): seq, exactly one
// target, a non-empty ID and a version ≥ 1. snapshot entries have no seq.
func Validate(e store.RevocationEntry, snapshot bool) error {
	if !snapshot && e.Seq == 0 {
		return errInvalid
	}
	switch {
	case e.UserID != "" && e.ServerID == "" && e.AuthVersion >= 1 && e.GrantGeneration == 0:
	case e.ServerID != "" && e.UserID == "" && e.GrantGeneration >= 1 && e.AuthVersion == 0:
	default:
		return errInvalid
	}
	return nil
}

var errInvalid = errors.New("revocation: invalid entry")

// SortEntries orders entries by seq (catch-up batches are applied ascending).
func SortEntries(entries []store.RevocationEntry) {
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
}
