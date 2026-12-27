package nodesettings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
)

// The daemon settings of a node (NodeSettings.daemon, SPEC-0017 D9 to D11,
// TASK-0539). They are part of the revisioned snapshot, but the node may refuse
// them or go back to its previous values, so what it answers is stored next to
// them in infra.node_daemon_settings. Every writer of that row holds the row
// lock of the node, and only the node itself can answer for it (S-04).

// DaemonField is NodeSettings.daemon as NodeRuntimeReport names it.
const DaemonField = "daemon"

const daemonContractVersion = "v1.13"

// States of the daemon settings of a node.
const (
	DaemonPending    = "pending"
	DaemonApplied    = "applied"
	DaemonRejected   = "rejected"
	DaemonRolledBack = "rolled_back"
)

var daemonStatuses = map[daemonv1.NodeSettingsStatus]string{
	daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_APPLIED:     DaemonApplied,
	daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_REJECTED:    DaemonRejected,
	daemonv1.NodeSettingsStatus_NODE_SETTINGS_STATUS_ROLLED_BACK: DaemonRolledBack,
}

// Bounds of what a node reports (S-07, node_link.proto).
const (
	maxRejectedFields  = 32
	maxDaemonRows      = 128
	maxDaemonRowValue  = 16 << 10
	maxDaemonRowsBytes = 64 << 10
	maxOpenListeners   = 8
	// listenerOverlap is how long a node serves a previous listener.
	listenerOverlap = 10 * time.Minute
)

// RejectedField is a setting the node refused.
type RejectedField struct {
	Field string         `json:"field"`
	Code  apierrors.Code `json:"code"`
}

// DaemonRow is one value in force on the node, as it reported it.
type DaemonRow struct {
	Name string `json:"name"`
	// Value is nil for a secret (S-13).
	Value *string `json:"value"`
	// Source is default, env, flag or remote.
	Source string `json:"source"`
}

// OpenListener is a previous listener that still accepts connections.
type OpenListener struct {
	Field    string    `json:"field"`
	Address  string    `json:"address"`
	ClosesAt time.Time `json:"closes_at"`
}

// DaemonView is what the panel knows about the daemon settings of a node.
type DaemonView struct {
	Configured daemonsettings.Settings
	// Effective is nil until the node reported it.
	Effective     []DaemonRow
	Locked        []string
	Status        string
	Rejected      []RejectedField
	OpenListeners []OpenListener
}

// DaemonUpdate changes the named fields to their value in Values; one that is
// nil there goes back to the node's own value.
type DaemonUpdate struct {
	Values daemonsettings.Settings
	Fields []string
}

// DaemonNode is what the caller knows about the node it has locked.
type DaemonNode struct {
	// Supported: the node negotiated the contract with the daemon settings.
	Supported bool
	// Unsupported are the settings this build of the node cannot apply.
	Unsupported []string
	MemoryMiB   int64
}

// daemonState is a row of infra.node_daemon_settings with the columns of the
// node that belong to it.
type daemonState struct {
	configured      daemonsettings.Settings
	changedRevision *int64
	status          *string
	rejected        []RejectedField
	outcomeRevision *int64
	outcomeEpoch    *int64
	listeners       listenerHistory
	open            []OpenListener
	effective       []DaemonRow
	locked          []string

	revision  int64
	epoch     int64
	publicURL string
	apiPort   *int32
	sftpPort  *int32
}

func readDaemonState(ctx context.Context, q db.DBTX, nodeID string) (daemonState, error) {
	var s daemonState
	var configured, rejected, listeners, open, effective []byte
	err := q.QueryRow(ctx, `SELECT n.settings_revision, n.enrollment_epoch, n.public_url, n.api_port, n.sftp_port,
coalesce(d.configured, '{}'), d.changed_revision, d.status, coalesce(d.rejected_fields, '[]'), d.outcome_revision, d.outcome_epoch,
coalesce(d.listeners, '{}'), coalesce(d.open_listeners, '[]'), d.effective, d.locked_fields
FROM infra.nodes n LEFT JOIN infra.node_daemon_settings d ON d.node_id = n.id WHERE n.id = $1`, nodeID).
		Scan(&s.revision, &s.epoch, &s.publicURL, &s.apiPort, &s.sftpPort, &configured, &s.changedRevision, &s.status, &rejected,
			&s.outcomeRevision, &s.outcomeEpoch, &listeners, &open, &effective, &s.locked)
	if err != nil {
		return s, fmt.Errorf("node settings: daemon settings: %w", err)
	}
	for _, part := range []struct {
		raw []byte
		dst any
	}{{configured, &s.configured}, {rejected, &s.rejected}, {listeners, &s.listeners}, {open, &s.open}, {effective, &s.effective}} {
		if part.raw == nil {
			continue
		}
		if err := json.Unmarshal(part.raw, part.dst); err != nil {
			return s, fmt.Errorf("node settings: daemon settings: %w", err)
		}
	}
	return s, nil
}

// answered reports whether the stored answer covers the last change.
func (s daemonState) answered() bool {
	return s.outcomeEpoch != nil && *s.outcomeEpoch == s.epoch && (s.changedRevision == nil || *s.outcomeRevision >= *s.changedRevision)
}

// ReadDaemon returns the view of a node. supported and unsupported are those of
// DaemonNode: a node that cannot apply the settings never counts as one that
// did, whatever an earlier daemon of it answered.
func ReadDaemon(ctx context.Context, q db.DBTX, nodeID string, supported bool, unsupported []string, now time.Time) (DaemonView, error) {
	s, err := readDaemonState(ctx, q, nodeID)
	if err != nil {
		return DaemonView{}, err
	}
	v := DaemonView{Configured: s.configured, Locked: s.locked, Status: DaemonPending, Rejected: []RejectedField{},
		OpenListeners: stillOpen(s.open, now)}
	if supported {
		v.Effective = s.effective
	}
	able := supported && !slices.Contains(unsupported, DaemonField)
	switch {
	case !able && s.configured.IsZero(), able && s.changedRevision == nil:
		v.Status = DaemonApplied
	case able && s.answered():
		v.Status = *s.status
	}
	if able && s.answered() {
		v.Rejected = s.rejected
	}
	return v, nil
}

// SetDaemonTx validates and stores the update under the caller's node lock
// (infra.Service.LockNode). It returns the changed fields and whether the
// public URL of the node moved with its listener. The revision it raises
// delivers the values through the outbox.
func SetDaemonTx(ctx context.Context, tx pgx.Tx, nodeID string, update DaemonUpdate, node DaemonNode, now time.Time) (changed []string, moved bool, err error) {
	if err := validateDaemon(update.Values, node.MemoryMiB); err != nil {
		return nil, false, err
	}
	if err := refuseUnsupported([]string{DaemonField}, daemonContractVersion, node.Supported, node.Unsupported); err != nil {
		return nil, false, err
	}
	s, err := readDaemonState(ctx, tx, nodeID)
	if err != nil {
		return nil, false, err
	}
	next := s.configured.With(update.Values, update.Fields)
	changed = next.Changed(s.configured)
	if len(changed) == 0 {
		return nil, false, nil
	}
	if err := RefuseLocked(changed, s.locked); err != nil {
		return nil, false, err
	}
	want := s.want(next, changed)
	if err := s.refusePorts(ctx, tx, nodeID, changed, want, now); err != nil {
		return nil, false, err
	}
	address := s.address()
	if slices.Contains(changed, daemonsettings.Listen) || slices.Contains(changed, daemonsettings.SFTPListen) {
		address = s.move(want)
	}
	if err := tx.QueryRow(ctx, `UPDATE infra.nodes SET public_url = $2, api_port = $3, sftp_port = $4, settings_revision = settings_revision + 1
WHERE id = $1 RETURNING settings_revision`, nodeID, address.publicURL, address.apiPort, address.sftpPort).Scan(&want.Revision); err != nil {
		return nil, false, fmt.Errorf("node settings: daemon settings: %w", err)
	}
	s.listeners.push(want)
	if _, err := tx.Exec(ctx, `INSERT INTO infra.node_daemon_settings (node_id, configured, changed_revision, listeners) VALUES ($1, $2, $3, $4)
ON CONFLICT (node_id) DO UPDATE SET configured = EXCLUDED.configured, changed_revision = EXCLUDED.changed_revision, listeners = EXCLUDED.listeners`,
		nodeID, next, want.Revision, s.listeners); err != nil {
		return nil, false, fmt.Errorf("node settings: daemon settings: %w", err)
	}
	return changed, address.publicURL != s.publicURL, nil
}

func validateDaemon(values daemonsettings.Settings, memoryMiB int64) error {
	invalid := values.Invalid()
	if m := values.InstallerMemoryMiB; m != nil && memoryMiB > 0 && *m > memoryMiB && !slices.Contains(invalid, daemonsettings.InstallerMemoryMiB) {
		invalid = append(invalid, daemonsettings.InstallerMemoryMiB)
	}
	if len(invalid) == 0 {
		return nil
	}
	return problem.Validation(fieldErrors(invalid, apierrors.ValidationFailed)...)
}

func fieldErrors(names []string, code apierrors.Code) []problem.FieldError {
	out := make([]problem.FieldError, 0, len(names))
	for _, name := range names {
		out = append(out, problem.Field("/"+name, code))
	}
	return out
}

// RefuseLocked refuses a change of settings the node keeps at its local values
// (SPEC-0014 D59, SPEC-0017 D9.2), with one entry per field.
func RefuseLocked(changed, locked []string) error {
	var fields []string
	for _, name := range changed {
		if slices.Contains(locked, name) {
			fields = append(fields, name)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	p := problem.New(apierrors.RemoteSettingsDisabled, "The node keeps its local value for "+strings.Join(fields, ", ")+"; change it on the node.")
	p.Fields = fieldErrors(fields, apierrors.RemoteSettingsDisabled)
	return p
}

// refusePorts refuses a new listener on a port the node already uses: that of
// an allocation, of the other listener, also while the node may still serve its
// previous address, or of a database host its containers may reach (S-15).
func (s daemonState) refusePorts(ctx context.Context, tx pgx.Tx, nodeID string, changed []string, want listenerChange, now time.Time) error {
	var fields []string
	for _, l := range []struct {
		field, other string
		reported     *int32 // the port of the other listener
	}{
		{daemonsettings.Listen, daemonsettings.SFTPListen, s.sftpPort},
		{daemonsettings.SFTPListen, daemonsettings.Listen, s.apiPort},
	} {
		port := listenPort(want.of(l.field))
		if port == 0 || !slices.Contains(changed, l.field) {
			continue
		}
		used := port == listenPort(want.of(l.other)) || l.reported != nil && port == *l.reported
		for _, c := range s.listeners.inUse() {
			used = used || port == listenPort(c.of(l.other))
		}
		for _, o := range stillOpen(s.open, now) {
			used = used || o.Field == l.other && port == listenPort(&o.Address)
		}
		if !used {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM infra.allocations WHERE node_id = $1 AND port = $2)
OR EXISTS (SELECT 1 FROM databases.hosts h CROSS JOIN LATERAL jsonb_array_elements(h.container_access) e
           WHERE e->>'node_id' = $1 AND (e->>'port')::integer = $2)`, nodeID, port).Scan(&used); err != nil {
				return fmt.Errorf("node settings: daemon ports: %w", err)
			}
		}
		if used {
			fields = append(fields, l.field)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	p := problem.New(apierrors.DaemonPortInUse, "")
	p.Fields = fieldErrors(fields, apierrors.DaemonPortInUse)
	return p
}

// want returns the listeners with the settings next. The first change of a
// listener also records which one the node had until then.
func (s *daemonState) want(next daemonsettings.Settings, changed []string) listenerChange {
	h := &s.listeners
	if len(h.Changes) == 0 {
		*h = listenerHistory{Epoch: s.epoch, Changes: []listenerChange{{}}}
	}
	newest := h.Changes[len(h.Changes)-1]
	value := func(field string, configured, before *string, def string) *string {
		switch {
		case slices.Contains(s.locked, field):
			return nil
		case configured != nil:
			return configured
		case slices.Contains(changed, field):
			return &def
		}
		return before
	}
	if slices.Contains(changed, daemonsettings.Listen) {
		had := s.reportedListen()
		for i := range h.Changes {
			if h.Changes[i].Listen == nil {
				h.Changes[i].Listen = &had
			}
		}
		if h.Public == "" {
			h.Public = had
		}
	}
	if slices.Contains(changed, daemonsettings.SFTPListen) {
		had := s.reportedSFTPListen()
		for i := range h.Changes {
			if h.Changes[i].SFTPListen == nil {
				h.Changes[i].SFTPListen = &had
			}
		}
	}
	return listenerChange{
		Listen:     value(daemonsettings.Listen, next.Listen, newest.Listen, daemonsettings.DefaultListen),
		SFTPListen: value(daemonsettings.SFTPListen, next.SFTPListen, newest.SFTPListen, daemonsettings.DefaultSFTPListen),
	}
}

// reportedListen is the data-path listener the node last told the panel: the
// port of its Hello, with the address of its runtime report where that has the
// same port.
func (s daemonState) reportedListen() string {
	if s.apiPort == nil {
		return daemonsettings.DefaultListen
	}
	return s.reportedListener(daemonsettings.Listen, *s.apiPort)
}

// reportedSFTPListen is reportedListen for SFTP; a Hello without SFTP says that
// it is off.
func (s daemonState) reportedSFTPListen() string {
	if s.sftpPort == nil {
		return ""
	}
	return s.reportedListener(daemonsettings.SFTPListen, *s.sftpPort)
}

func (s daemonState) reportedListener(field string, port int32) string {
	for _, row := range s.effective {
		if row.Name == field && listenPort(row.Value) == port {
			return *row.Value
		}
	}
	return ":" + strconv.Itoa(int(port))
}

// nodeAddress are the columns of the node that follow its listeners.
type nodeAddress struct {
	publicURL string
	apiPort   *int32
	sftpPort  *int32
}

func (s daemonState) address() nodeAddress {
	return nodeAddress{publicURL: s.publicURL, apiPort: s.apiPort, sftpPort: s.sftpPort}
}

// move returns the node's address with the listeners of to and records it as
// the public one. The port of the public URL follows only when it is the port
// of the listener: behind a proxy or a port forwarding it is another one that
// stays right. A listener the panel does not decide, because it never did or
// because the node locks it, stays as the node reports it. So does SFTP that
// goes on or off: its port only stands with the fingerprint of the host key,
// which the next Hello brings or takes away.
func (s *daemonState) move(to listenerChange) nodeAddress {
	out := s.address()
	if to.Listen != nil && !slices.Contains(s.locked, daemonsettings.Listen) {
		port := listenPort(to.Listen)
		out.publicURL = withPort(s.publicURL, listenPort(&s.listeners.Public), port)
		out.apiPort = &port
		s.listeners.Public = *to.Listen
	}
	if port := listenPort(to.SFTPListen); port != 0 && s.sftpPort != nil && !slices.Contains(s.locked, daemonsettings.SFTPListen) {
		out.sftpPort = &port
	}
	return out
}

// withPort changes the port of a public URL from one to another; another port
// stays.
func withPort(raw string, from, to int32) string {
	u, err := url.Parse(raw)
	if err != nil || from == to {
		return raw
	}
	port, def := u.Port(), map[string]string{"https": "443", "http": "80"}[u.Scheme]
	if port == "" {
		port = def
	}
	if port != strconv.Itoa(int(from)) {
		return raw
	}
	host := u.Hostname()
	if next := strconv.Itoa(int(to)); next != def {
		u.Host = net.JoinHostPort(host, next)
	} else if u.Host = host; strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	}
	return u.String()
}

// listenPort is the port of a listener; 0 for none.
func listenPort(address *string) int32 {
	if address == nil {
		return 0
	}
	_, port, _ := daemonsettings.ParseListen(*address)
	return int32(port)
}

// listenerChange are the listeners from a settings revision on. Nil is a
// listener the panel does not decide.
type listenerChange struct {
	Revision   int64   `json:"revision"`
	Listen     *string `json:"listen,omitempty"`
	SFTPListen *string `json:"sftp_listen,omitempty"`
}

func (c listenerChange) of(field string) *string {
	if field == daemonsettings.SFTPListen {
		return c.SFTPListen
	}
	return c.Listen
}

// listenerHistory has the listeners the node used before its last answer, those
// it uses and those of every change it has not answered, in the order of their
// revisions. Several changes can be on their way, and the node may refuse the
// newest one or go back after it applied it.
type listenerHistory struct {
	// Epoch is the enrollment the history belongs to.
	Epoch   int64            `json:"epoch"`
	Changes []listenerChange `json:"changes"`
	// InForce is the index of the listeners the node uses.
	InForce int `json:"in_force"`
	// Public is the listener the node's public URL was last set for.
	Public string `json:"public"`
}

// maxListenerChanges bounds the changes without an answer.
const maxListenerChanges = 16

func (h *listenerHistory) push(c listenerChange) {
	h.Changes = append(h.Changes, c)
	if len(h.Changes) > maxListenerChanges {
		h.Changes = slices.Delete(h.Changes, h.InForce+1, h.InForce+2)
	}
}

// inUse are the listeners the node uses or may start to use.
func (h listenerHistory) inUse() []listenerChange {
	if h.InForce >= len(h.Changes) {
		return nil
	}
	return h.Changes[h.InForce:]
}

// answer records what the node did with a revision. from is the previous
// listener when the node moved to another one, and last reports whether the
// answer covers the newest change.
func (h *listenerHistory) answer(revision int64, status string) (from *listenerChange, last bool) {
	i := -1
	for j, c := range h.Changes {
		if c.Revision <= revision {
			i = j
		}
	}
	if i < 0 {
		return nil, false
	}
	last = i == len(h.Changes)-1
	switch {
	case status == DaemonApplied && i > h.InForce:
		previous := h.Changes[h.InForce]
		h.Changes = append([]listenerChange{previous}, h.Changes[i:]...)
		h.InForce = 1
		return &previous, last
	case status == DaemonRolledBack && i == h.InForce && i > 0:
		h.InForce--
	}
	return nil, last
}

// stillOpen returns the listeners that are not closed at now.
func stillOpen(open []OpenListener, now time.Time) []OpenListener {
	out := make([]OpenListener, 0, len(open))
	for _, o := range open {
		if o.ClosesAt.After(now) {
			out = append(out, o)
		}
	}
	return out
}

// DaemonPorts returns the ports the node uses for its listeners or may use
// after a change it has not answered, and those of previous listeners it still
// serves, from the columns listeners and open_listeners. No allocation may take
// one of them.
func DaemonPorts(listeners, open []byte, now time.Time) ([]int32, error) {
	var h listenerHistory
	var o []OpenListener
	if err := errors.Join(json.Unmarshal(listeners, &h), json.Unmarshal(open, &o)); err != nil {
		return nil, fmt.Errorf("node settings: daemon ports: %w", err)
	}
	var ports []int32
	add := func(address *string) {
		if port := listenPort(address); port != 0 && !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	for _, c := range h.inUse() {
		add(c.Listen)
		add(c.SFTPListen)
	}
	for _, l := range stillOpen(o, now) {
		add(&l.Address)
	}
	return ports, nil
}

// ApplyOutcomeTx stores what a node did with a settings revision (a command
// result or a runtime report) and gives it back its previous public address
// when it refused the last change or went back after it. The caller holds the
// node with infra.Service.LockNode, because the address is in its row. It
// reports whether the public URL changed. An outcome without a status says that
// the node did not process the settings, so they stay pending.
func (s *Service) ApplyOutcomeTx(ctx context.Context, tx pgx.Tx, nodeID string, epoch int64, outcome *daemonv1.NodeSettingsOutcome) (moved bool, err error) {
	status, ok := daemonStatuses[outcome.GetStatus()]
	if !ok || outcome.GetSettingsRevision() == 0 || outcome.GetSettingsRevision() > math.MaxInt64 {
		return false, nil
	}
	st, err := readDaemonState(ctx, tx, nodeID)
	if err != nil {
		return false, err
	}
	revision := int64(outcome.GetSettingsRevision()) //nolint:gosec // bounded above
	// The panel never sent a later revision, and an older answer is repeated
	// from the node's journal. After a rollback the node does not apply the
	// same revision again.
	if epoch != st.epoch || revision > st.revision {
		return false, nil
	}
	if st.outcomeEpoch != nil && *st.outcomeEpoch == epoch && (revision < *st.outcomeRevision ||
		revision == *st.outcomeRevision && *st.status == DaemonRolledBack && status != DaemonRolledBack) {
		return false, nil
	}
	rejected := rejectedFields(outcome.GetRejectedFields())
	if status == DaemonRejected && !slices.ContainsFunc(rejected, func(f RejectedField) bool { return daemonsettings.IsField(f.Field) }) {
		status = DaemonApplied // only a setting outside the block was refused
	}
	now := s.now()
	open := stillOpen(st.open, now)
	if len(st.listeners.Changes) > 0 && st.listeners.Epoch != epoch {
		// Another daemon: it starts with its own listeners.
		newest, first := st.listeners.Changes[len(st.listeners.Changes)-1], listenerChange{}
		if newest.Listen != nil {
			first.Listen = new(st.reportedListen())
		}
		if newest.SFTPListen != nil {
			first.SFTPListen = new(st.reportedSFTPListen())
		}
		st.listeners.Epoch, st.listeners.InForce, st.listeners.Changes = epoch, 0, []listenerChange{first, newest}
		open = []OpenListener{}
	}
	address := st.address()
	// A repeated answer moves nothing: the node's Hello may know better by now.
	news := !st.answered() || *st.status != status
	previous, last := st.listeners.answer(revision, status)
	if last && news {
		address = st.move(st.listeners.Changes[st.listeners.InForce])
	}
	if len(st.listeners.Changes) > 0 {
		open = closing(open, previous, st.listeners.Changes[st.listeners.InForce], now.Add(listenerOverlap))
	}
	if _, err := tx.Exec(ctx, `INSERT INTO infra.node_daemon_settings (node_id, status, rejected_fields, outcome_revision, outcome_epoch, listeners, open_listeners)
VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (node_id) DO UPDATE SET status = EXCLUDED.status, rejected_fields = EXCLUDED.rejected_fields,
outcome_revision = EXCLUDED.outcome_revision, outcome_epoch = EXCLUDED.outcome_epoch, listeners = EXCLUDED.listeners, open_listeners = EXCLUDED.open_listeners`,
		nodeID, status, rejected, revision, epoch, st.listeners, open); err != nil {
		return false, fmt.Errorf("node settings: outcome: %w", err)
	}
	// A new address raises the revision, and the node answers the same values
	// once more; then nothing changes any more.
	if _, err := tx.Exec(ctx, `UPDATE infra.nodes SET public_url = $2, api_port = $3, sftp_port = $4
WHERE id = $1 AND (public_url, api_port, sftp_port) IS DISTINCT FROM ($2, $3, $4)`, nodeID, address.publicURL, address.apiPort, address.sftpPort); err != nil {
		return false, fmt.Errorf("node settings: node address: %w", err)
	}
	return address.publicURL != st.publicURL, nil
}

// closing returns the previous listeners the node still serves while it uses
// those of to: an address that is in force again is not one of them, and those
// of from, unless nil, join them. The node closes the oldest above the bound.
func closing(open []OpenListener, from *listenerChange, to listenerChange, at time.Time) []OpenListener {
	out := slices.Clone(open)
	for _, field := range []string{daemonsettings.Listen, daemonsettings.SFTPListen} {
		now := to.of(field)
		if now == nil {
			continue
		}
		out = slices.DeleteFunc(out, func(o OpenListener) bool { return o.Field == field && o.Address == *now })
		if from == nil {
			continue
		}
		if old := from.of(field); old != nil && *old != "" && *old != *now {
			out = append(out, OpenListener{Field: field, Address: *old, ClosesAt: at})
		}
	}
	return out[max(0, len(out)-maxOpenListeners):]
}

// rejectedCodes are the codes a node may give for a refused setting; the panel
// reads any other as internal.
var rejectedCodes = []apierrors.Code{apierrors.DaemonAddressUnavailable, apierrors.DaemonPortInUse, apierrors.DaemonTimezoneUnknown, apierrors.DaemonSettingOutOfRange}

// rejectedFields keeps the entries that name a setting, each once (S-07).
func rejectedFields(reported []*daemonv1.RejectedNodeSetting) []RejectedField {
	out := []RejectedField{}
	for _, r := range reported {
		name := r.GetField()
		if len(out) == maxRejectedFields || !IsNodeSetting(name) && !daemonsettings.IsField(name) ||
			slices.ContainsFunc(out, func(f RejectedField) bool { return f.Field == name }) {
			continue
		}
		code := apierrors.Code(r.GetCode())
		if !slices.Contains(rejectedCodes, code) {
			code = apierrors.Internal
		}
		out = append(out, RejectedField{Field: name, Code: code})
	}
	return out
}

// IsNodeSetting reports whether name is a field of NodeSettings that carries a
// setting; the daemon settings in it have their own names.
func IsNodeSetting(name string) bool {
	return name != DaemonField && name != "settings_revision" && settingNames[name]
}

var settingNames = func() map[string]bool {
	names := map[string]bool{}
	fields := (&daemonv1.NodeSettings{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		names[string(fields.Get(i).Name())] = true
	}
	return names
}()

var daemonRowName = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

var daemonSources = map[daemonv1.DaemonSettingSource]string{
	daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_DEFAULT: "default",
	daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_ENV:     "env",
	daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_FLAG:    "flag",
	daemonv1.DaemonSettingSource_DAEMON_SETTING_SOURCE_REMOTE:  "remote",
}

// secretRows are the local settings whose value is a secret or leads to one.
// The node leaves their value out; the panel does not store it either (S-13).
var secretRows = []string{"registry_auth_file", "token", "token_file"}

// daemonRows returns the values in force of a runtime report. They only inform,
// so a row outside its bounds is left out and the rest of the report counts.
// Nil means the node reported none.
func daemonRows(reported []*daemonv1.EffectiveDaemonSetting) []DaemonRow {
	var out []DaemonRow
	size := 0
	seen := map[string]bool{}
	for _, r := range reported {
		source, known := daemonSources[r.GetSource()]
		size += len(r.GetKey()) + len(r.GetValue())
		if len(out) == maxDaemonRows || size > maxDaemonRowsBytes {
			break
		}
		if !known || !daemonRowName.MatchString(r.GetKey()) || seen[r.GetKey()] || len(r.GetValue()) > maxDaemonRowValue || !printable(r.GetValue()) {
			continue
		}
		seen[r.GetKey()] = true
		row := DaemonRow{Name: r.GetKey(), Value: r.Value, Source: source}
		if slices.Contains(secretRows, row.Name) {
			row.Value = nil
		}
		out = append(out, row)
	}
	return out
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// CheckDaemonRows names how many values in force of a report are left out,
// without any text of the node.
func CheckDaemonRows(r *daemonv1.NodeRuntimeReport) error {
	if n, of := len(daemonRows(r.GetDaemonSettings())), len(r.GetDaemonSettings()); n != of {
		return fmt.Errorf("node settings: %d of %d daemon settings left out", of-n, of)
	}
	return nil
}

// SetReportTx stores the values in force and the locked fields of a runtime
// report. The caller holds the node lock and has checked the locked fields.
func SetReportTx(ctx context.Context, tx pgx.Tx, nodeID string, r *daemonv1.NodeRuntimeReport, locked []string) error {
	rows := daemonRows(r.GetDaemonSettings())
	var effective any
	if rows != nil {
		effective = rows
	}
	if _, err := tx.Exec(ctx, `INSERT INTO infra.node_daemon_settings (node_id, effective, locked_fields) VALUES ($1, $2, $3)
ON CONFLICT (node_id) DO UPDATE SET effective = EXCLUDED.effective, locked_fields = EXCLUDED.locked_fields`, nodeID, effective, locked); err != nil {
		return fmt.Errorf("node settings: runtime report: %w", err)
	}
	return nil
}
