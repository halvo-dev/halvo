package nodesettings

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// What the remote pulls of a node may reach (SPEC-0014 D78).
const (
	PullAllowlistField  = "pull_private_allowlist"
	PullPlainHTTPField  = "pull_plain_http"
	PullRedirectsField  = "pull_max_redirects"
	pullContractVersion = "v1.13"
	plainHTTPOff        = string(openapi.PullPlainHttpOff)
)

// PullTarget is one entry of the allowlist: a private address, a prefix or a
// DNS name, with its ports.
type PullTarget struct {
	Host  string   `json:"host"`
	Ports []uint32 `json:"ports"`
}

func (t PullTarget) equal(o PullTarget) bool {
	return t.Host == o.Host && slices.Equal(t.Ports, o.Ports)
}

// Pull holds the desired pull settings of a node.
type Pull struct {
	PrivateAllowlist []PullTarget
	// PlainHTTP is off, private or all.
	PlainHTTP    string
	MaxRedirects int32
}

var defaultPull = Pull{PlainHTTP: plainHTTPOff, MaxRedirects: safehttp.DefaultPullRedirects}

// PullUpdate preserves fields with nil values. An empty list removes every
// entry.
type PullUpdate struct {
	PrivateAllowlist *[]PullTarget
	PlainHTTP        *string
	MaxRedirects     *int32
}

func (u PullUpdate) merge(p Pull) Pull {
	keep(&p.PrivateAllowlist, u.PrivateAllowlist)
	keep(&p.PlainHTTP, u.PlainHTTP)
	keep(&p.MaxRedirects, u.MaxRedirects)
	return p
}

func (p Pull) changedFrom(old Pull) []string {
	var fields []string
	if !slices.EqualFunc(p.PrivateAllowlist, old.PrivateAllowlist, PullTarget.equal) {
		fields = append(fields, PullAllowlistField)
	}
	if p.PlainHTTP != old.PlainHTTP {
		fields = append(fields, PullPlainHTTPField)
	}
	if p.MaxRedirects != old.MaxRedirects {
		fields = append(fields, PullRedirectsField)
	}
	return fields
}

// Overrides returns the fields with non-default values.
func (p Pull) Overrides() []string { return p.changedFrom(defaultPull) }

// validate checks the values and brings the entries into the form they are
// stored in. A refused entry is named with the part that is wrong, and the
// detail says why.
func (u PullUpdate) validate() (PullUpdate, error) {
	var fields []problem.FieldError
	var reasons []string
	if u.PrivateAllowlist != nil {
		entries := *u.PrivateAllowlist
		if len(entries) > safehttp.MaxPrivateTargets {
			fields = append(fields, problem.Field("/"+PullAllowlistField, apierrors.ValidationFailed))
			reasons = append(reasons, PullAllowlistField+": at most "+strconv.Itoa(safehttp.MaxPrivateTargets)+" entries")
			entries = nil
		}
		stored := make([]PullTarget, 0, len(entries))
		for i, entry := range entries {
			for _, part := range entry.refusedParts() {
				pointer := "/" + PullAllowlistField + "/" + strconv.Itoa(i) + "/" + part.name
				fields = append(fields, problem.Field(pointer, apierrors.ValidationFailed))
				reasons = append(reasons, pointer+": "+part.reason)
			}
			stored = append(stored, entry.stored())
		}
		u.PrivateAllowlist = &stored
	}
	if u.PlainHTTP != nil && !openapi.PullPlainHttpMode(*u.PlainHTTP).Valid() {
		fields = append(fields, problem.Field("/"+PullPlainHTTPField, apierrors.ValidationFailed))
	}
	if n := u.MaxRedirects; n != nil && (*n < 0 || *n > safehttp.MaxRedirectsLimit) {
		fields = append(fields, problem.Field("/"+PullRedirectsField, apierrors.ValidationFailed))
	}
	if len(fields) == 0 {
		return u, nil
	}
	err := problem.Validation(fields...)
	err.Detail = strings.Join(reasons, "; ")
	return u, err
}

type refusedPart struct{ name, reason string }

// refusedParts asks safehttp about the host and the ports on their own, each
// next to a valid other part, so that both are named.
func (t PullTarget) refusedParts() []refusedPart {
	var refused []refusedPart
	for _, part := range []struct {
		name, host string
		ports      []uint32
	}{{"host", t.Host, []uint32{443}}, {"ports", "10.0.0.1", t.Ports}} {
		if _, err := safehttp.ParsePrivateTarget(part.host, part.ports); err != nil {
			reason := strings.TrimPrefix(err.Error(), safehttp.ErrInvalidPrivateTarget.Error()+": ")
			refused = append(refused, refusedPart{part.name, reason})
		}
	}
	return refused
}

// stored returns the entry as safehttp compares it: names in lower case, the
// ports sorted and each of them once.
func (t PullTarget) stored() PullTarget {
	ports := slices.Clone(t.Ports)
	slices.Sort(ports)
	return PullTarget{Host: strings.ToLower(t.Host), Ports: slices.Compact(ports)}
}

// addTo sets the overrides in the wire snapshot. A default stays unset, which
// selects the same value in the daemon.
func (p Pull) addTo(out *daemonv1.NodeSettings) {
	for _, t := range p.PrivateAllowlist {
		out.PullPrivateAllowlist = append(out.PullPrivateAllowlist, &daemonv1.PullAllowEntry{Host: t.Host, Ports: t.Ports})
	}
	switch openapi.PullPlainHttpMode(p.PlainHTTP) {
	case openapi.PullPlainHttpPrivate:
		out.PullPlainHttp = daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_PRIVATE
	case openapi.PullPlainHttpAll:
		out.PullPlainHttp = daemonv1.PullPlainHttp_PULL_PLAIN_HTTP_ALL
	case openapi.PullPlainHttpOff:
	}
	if p.MaxRedirects != defaultPull.MaxRedirects {
		n := uint32(max(p.MaxRedirects, 0))
		out.PullMaxRedirects = &n
	}
}

// ReadPull reads the stored values for the API view and the wire snapshot.
func ReadPull(ctx context.Context, q db.DBTX, nodeID string) (Pull, error) {
	var p Pull
	var entries []byte
	if err := q.QueryRow(ctx, `SELECT pull_private_allowlist, pull_plain_http, pull_max_redirects FROM infra.nodes WHERE id = $1`, nodeID).
		Scan(&entries, &p.PlainHTTP, &p.MaxRedirects); err != nil {
		return p, err
	}
	return p, json.Unmarshal(entries, &p.PrivateAllowlist)
}

// SetPullTx validates and stores the supplied settings under the caller's node
// lock. A changed revision queues delivery through the existing outbox.
func SetPullTx(ctx context.Context, tx pgx.Tx, nodeID string, update PullUpdate, supported bool, unsupported []string) ([]string, error) {
	update, err := update.validate()
	if err != nil {
		return nil, err
	}
	if err := refuseUnsupported(update.merge(defaultPull).Overrides(), pullContractVersion, supported, unsupported); err != nil {
		return nil, err
	}
	old, err := ReadPull(ctx, tx, nodeID)
	if err != nil {
		return nil, err
	}
	next := update.merge(old)
	changed := next.changedFrom(old)
	if len(changed) == 0 {
		return nil, nil
	}
	entries, err := json.Marshal(next.PrivateAllowlist)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE infra.nodes SET pull_private_allowlist = $2, pull_plain_http = $3, pull_max_redirects = $4,
settings_revision = settings_revision + 1 WHERE id = $1`, nodeID, entries, next.PlainHTTP, next.MaxRedirects)
	return changed, err
}
