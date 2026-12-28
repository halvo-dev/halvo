// Package gatewayproxy enforces the restic layout and durable upload budgets (D86–D87).
package gatewayproxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/halvo/halvo/internal/shared/atomicfile"
	"github.com/halvo/halvo/internal/shared/ids"
)

// panelFile is how the gateway's files are written: 0600, missing parent
// directories created 0700.
var panelFile = atomicfile.Options{Perm: 0o600, MkdirPerm: 0o700}

// Config is the operator-owned configuration. The public listener always uses TLS.
type Config struct {
	Now          func() time.Time `json:"-"`
	Listen       string           `json:"listen"`
	TLSCert      string           `json:"tls_cert"`
	TLSKey       string           `json:"tls_key"`
	Network      string           `json:"network"`
	Upstream     string           `json:"upstream"`
	BudgetsFile  string           `json:"budgets_file"`
	HtpasswdFile string           `json:"htpasswd_file,omitempty"`
	StateFile    string           `json:"state_file"`
	PathPrefix   string           `json:"path_prefix,omitempty"`
	TargetID     string           `json:"target_id,omitempty"`
	// Set only after the CLI has successfully restarted the local backend,
	// proving pre-crash requests cannot keep writing after reconciliation.
	RecoveredRequestsEnded bool `json:"-"`
	// Transport and FreeBytes are test seams; neither is configurable through JSON.
	Transport http.RoundTripper     `json:"-"`
	FreeBytes func() (int64, error) `json:"-"`
}

// Budget is the panel's real backend measurement and bound of one repository.
type Budget struct {
	Bound int64 `json:"bound"`
	Used  int64 `json:"used"`
	// UploadedAtStart is the monotonic counter captured BEFORE measurement.
	UploadedAtStart int64 `json:"uploaded_at_start"`
}

// Budgets is rewritten atomically by gateway_sync. Revision increases after each
// measurement; a reload of the same revision never releases charged bytes.
type Budgets struct {
	ConfigurationID     string            `json:"configuration_id,omitempty"`
	RefusalAckJournalID string            `json:"refusal_ack_journal_id,omitempty"`
	RefusalAckSequence  int64             `json:"refusal_ack_sequence,omitempty"`
	Revision            int64             `json:"revision"`
	MaxBytes            *int64            `json:"max_bytes"`
	MinFreeBytes        int64             `json:"min_free_bytes"`
	DiskRoot            string            `json:"disk_root,omitempty"`
	Used                int64             `json:"used"`
	UploadedAtStart     int64             `json:"uploaded_at_start"`
	Repositories        map[string]Budget `json:"repositories"`
}

// Usage reports bytes charged and reservations for requests in flight.
type Usage struct {
	Used     int64 `json:"used"`
	InFlight int64 `json:"in_flight"`
	Uploaded int64 `json:"uploaded"`
}

type counters struct {
	AppliedRevision  int64            `json:"applied_revision"`
	ConfigurationID  string           `json:"configuration_id,omitempty"`
	RefusalJournalID string           `json:"refusal_journal_id,omitempty"`
	RefusalSequence  int64            `json:"refusal_sequence,omitempty"`
	Refusals         []Refusal        `json:"refusals,omitempty"`
	Revision         int64            `json:"revision"`
	Used             int64            `json:"used"`
	Repos            map[string]int64 `json:"repositories"`
	Uploaded         map[string]int64 `json:"uploaded"`
	TotalUploaded    int64            `json:"total_uploaded"`
	Reserved         map[string]int64 `json:"reserved,omitempty"`
	Unreconciled     map[string]int64 `json:"unreconciled,omitempty"`
}

// Watermark is captured before backend measurement. Later uploads are retained
// in addition to the measured bytes when a newer measurement is reconciled.
type Watermark struct {
	TotalUploaded int64
	Uploaded      map[string]int64
}

// ReadWatermark reads the proxy's atomically published, secret-free state file.
func ReadWatermark(path string) (Watermark, error) {
	s, err := readJSON[counters](path)
	if errors.Is(err, os.ErrNotExist) {
		return Watermark{Uploaded: map[string]int64{}}, nil
	}
	if err != nil {
		return Watermark{}, err
	}
	if s.TotalUploaded < 0 || s.Uploaded == nil {
		return Watermark{}, errors.New("gatewayproxy: invalid watermark")
	}
	for _, n := range s.Uploaded {
		if n < 0 {
			return Watermark{}, errors.New("gatewayproxy: invalid watermark")
		}
	}
	// Persisted Uploaded includes full in-flight reservations for crash safety.
	// A measurement watermark must exclude them: bytes not yet written cannot
	// be subtracted from a later upload's reconciliation delta.
	for id, n := range s.Reserved {
		if n < 0 || n > s.Uploaded[id] || n > s.TotalUploaded {
			return Watermark{}, errors.New("gatewayproxy: invalid reserved watermark")
		}
		s.Uploaded[id] -= n
		s.TotalUploaded -= n
	}
	return Watermark{TotalUploaded: s.TotalUploaded, Uploaded: s.Uploaded}, nil
}

// Proxy authenticates the repository before serializing budget admission.
// The upstream also authenticates and enforces append-only/private repositories.
type Proxy struct {
	mu          sync.Mutex
	cfg         Config
	budgets     Budgets
	state       counters
	flight      map[string]int64
	total       int64
	failed      bool
	forward     *httputil.ReverseProxy
	pending     *Budgets
	credentials *credentials
}

// AppliedConfiguration reads the proxy's durable acknowledgment, independently
// of the measurement revision which can wait for live uploads to end.
func AppliedConfiguration(path string) (int64, string, error) {
	s, err := readJSON[counters](path)
	return s.AppliedRevision, s.ConfigurationID, err
}

// New loads the durable counters. A missing state starts at the panel's measured
// usage; malformed state or bounds fail closed.
func New(cfg Config) (*Proxy, error) {
	if cfg.PathPrefix != "" && (!strings.HasPrefix(cfg.PathPrefix, "/") || strings.HasSuffix(cfg.PathPrefix, "/") || strings.Contains(cfg.PathPrefix, "..") || strings.Contains(cfg.PathPrefix, "//") || strings.ContainsAny(cfg.PathPrefix, "%\\\x00\r\n")) {
		return nil, errors.New("gatewayproxy: invalid path prefix")
	}
	if cfg.StateFile == "" || cfg.BudgetsFile == "" {
		return nil, errors.New("gatewayproxy: state and budgets files are required")
	}
	b, err := readJSON[Budgets](cfg.BudgetsFile)
	if err != nil || !validBudgets(b) {
		return nil, errors.New("gatewayproxy: invalid budgets file")
	}
	p := &Proxy{cfg: cfg, budgets: b, flight: map[string]int64{}}
	p.credentials, err = readCredentials(cfg)
	if err != nil {
		return nil, err
	}
	p.state, err = readJSON[counters](cfg.StateFile)
	if errors.Is(err, os.ErrNotExist) {
		p.state = counters{Repos: map[string]int64{}, Uploaded: map[string]int64{}}
		if err := p.reset(b); err != nil {
			return nil, err
		}
	} else if err != nil || p.state.Repos == nil || p.state.Used < 0 || p.state.Revision > b.Revision || p.state.AppliedRevision > b.Revision {
		return nil, errors.New("gatewayproxy: invalid counters file")
	}
	if !validRefusals(p.state) {
		return nil, errors.New("gatewayproxy: invalid refusal journal")
	}
	if p.state.RefusalJournalID == "" {
		p.state.RefusalJournalID = ids.New(ids.Command)
	}
	if err := p.ackRefusals(b); err != nil {
		return nil, err
	}
	if p.state.Unreconciled == nil {
		p.state.Unreconciled = map[string]int64{}
	}
	if cfg.RecoveredRequestsEnded {
		p.state.Unreconciled = map[string]int64{}
	} else {
		for id, n := range p.state.Reserved {
			if n < 0 || p.state.Unreconciled[id] > math.MaxInt64-n {
				return nil, errors.New("gatewayproxy: invalid reservations")
			}
			p.state.Unreconciled[id] += n
		}
	}
	p.state.Reserved = nil
	if p.state.Revision < b.Revision {
		if err := p.reset(b); err != nil {
			return nil, err
		}
	}
	for id, n := range p.state.Repos {
		if !ids.Valid(ids.BackupRepository, id) || n < 0 {
			return nil, errors.New("gatewayproxy: invalid repository counter")
		}
	}
	if p.state.Uploaded == nil || p.state.TotalUploaded < 0 {
		return nil, errors.New("gatewayproxy: invalid upload counters")
	}
	p.state.AppliedRevision, p.state.ConfigurationID = b.Revision, b.ConfigurationID
	if err := p.persist(); err != nil {
		return nil, err
	}
	tr := cfg.Transport
	if tr == nil {
		tr, err = localTransport(cfg)
		if err != nil {
			return nil, err
		}
	}
	p.forward = &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: "halvo-gateway.local"})
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			// net/http's transport returns a request body read error as the
			// round trip's error, after closing the upstream connection.
			if errors.Is(err, errContentMismatch) {
				http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
				return
			}
			http.Error(w, "Gateway unavailable.", http.StatusBadGateway)
		},
	}
	return p, nil
}

func readJSON[T any](path string) (T, error) {
	var v T
	f, err := os.Open(path) //nolint:gosec // operator-owned configuration/state
	if err != nil {
		return v, err
	}
	defer func() { _ = f.Close() }()
	d := json.NewDecoder(io.LimitReader(f, 16<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return v, err
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return v, errors.New("gatewayproxy: trailing data")
	}
	return v, nil
}

func validBudgets(b Budgets) bool {
	if b.ConfigurationID != "" && !ids.Valid(ids.Command, b.ConfigurationID) {
		return false
	}
	if b.RefusalAckSequence > 0 && b.RefusalAckJournalID == "" {
		return false
	}
	if b.RefusalAckSequence < 0 || b.RefusalAckJournalID != "" && !ids.Valid(ids.Command, b.RefusalAckJournalID) {
		return false
	}
	if b.Revision < 1 || b.Used < 0 || b.MinFreeBytes < 0 || b.Repositories == nil || (b.MaxBytes != nil && *b.MaxBytes < 1) {
		return false
	}
	for id, r := range b.Repositories {
		if !ids.Valid(ids.BackupRepository, id) || r.Used < 0 || r.Bound < 1 || r.UploadedAtStart < 0 {
			return false
		}
	}
	return true
}

func (p *Proxy) reset(b Budgets) error {
	if b.UploadedAtStart < 0 || b.UploadedAtStart > p.state.TotalUploaded {
		return errors.New("gatewayproxy: invalid measurement watermark")
	}
	used := b.Used + (p.state.TotalUploaded - b.UploadedAtStart)
	if used < b.Used {
		return errors.New("gatewayproxy: usage overflow")
	}
	for _, n := range p.state.Unreconciled {
		if n < 0 || used > math.MaxInt64-n {
			return errors.New("gatewayproxy: usage overflow")
		}
		used += n
	}
	next := counters{AppliedRevision: p.state.AppliedRevision, ConfigurationID: p.state.ConfigurationID, RefusalJournalID: p.state.RefusalJournalID, RefusalSequence: p.state.RefusalSequence, Refusals: p.state.Refusals, Revision: b.Revision, Used: used, Repos: map[string]int64{}, Uploaded: p.state.Uploaded, TotalUploaded: p.state.TotalUploaded, Unreconciled: p.state.Unreconciled}
	for id, r := range b.Repositories {
		u, err := p.measuredRepositoryUsage(id, r)
		if err != nil {
			return err
		}
		next.Repos[id] = u
	}
	p.state = next
	return nil
}

func (p *Proxy) measuredRepositoryUsage(id string, r Budget) (int64, error) {
	uploaded := p.state.Uploaded[id]
	if r.UploadedAtStart > uploaded {
		return 0, errors.New("gatewayproxy: invalid repository watermark")
	}
	delta := uploaded - r.UploadedAtStart
	if r.Used > math.MaxInt64-delta {
		return 0, errors.New("gatewayproxy: usage overflow")
	}
	u := r.Used + delta
	if n := p.state.Unreconciled[id]; n < 0 || u > math.MaxInt64-n {
		return 0, errors.New("gatewayproxy: usage overflow")
	} else {
		u += n
	}
	return u, nil
}

// A repository's completed measurement can release its own old charge while
// other repositories keep writing. Their reservations/counters stay intact;
// target-wide overhead is reconciled separately when the target is idle.
func (p *Proxy) reconcileRepository(id string, b Budgets) error {
	r, exists := b.Repositories[id]
	if !exists || p.flight[id] != 0 {
		return nil
	}
	u, err := p.measuredRepositoryUsage(id, r)
	if err != nil {
		return err
	}
	change := u - p.state.Repos[id]
	if change >= 0 && p.state.Used > math.MaxInt64-change || change < 0 && p.state.Used < -change {
		return errors.New("gatewayproxy: usage overflow")
	}
	p.state.Repos[id] = u
	p.state.Used += change
	return nil
}

// Reload immediately applies admission bounds, repository additions and journal
// acknowledgments. Only measurement reconciliation waits for active uploads.
func (p *Proxy) Reload() error {
	b, err := readJSON[Budgets](p.cfg.BudgetsFile)
	if err != nil || !validBudgets(b) {
		return errors.New("gatewayproxy: invalid budgets file")
	}
	credentials, err := readCredentials(p.cfg)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if b.Revision < p.state.AppliedRevision {
		return errors.New("gatewayproxy: stale configuration")
	}
	if b.Revision > p.state.Revision {
		if p.total == 0 {
			if err := p.reset(b); err != nil {
				return err
			}
		} else {
			p.pending = &b
			for id := range b.Repositories {
				if err := p.reconcileRepository(id, b); err != nil {
					return err
				}
			}
		}
	}
	if err := p.ackRefusals(b); err != nil {
		return err
	}
	p.budgets = b
	credentials.authCache = p.credentials.authCache
	credentials.retain(credentials.hashes)
	credentials.verifying = p.credentials.verifying
	p.credentials = credentials
	p.state.AppliedRevision, p.state.ConfigurationID = b.Revision, b.ConfigurationID
	for id, r := range b.Repositories {
		if _, ok := p.state.Repos[id]; !ok {
			p.state.Repos[id] = r.Used
		}
	}
	if err := p.persist(); err != nil {
		p.failed = true
		return err
	}
	return nil
}

// Usage returns a copy, so callers cannot change admission counters.
func (p *Proxy) Usage() map[string]Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := make(map[string]Usage, len(p.state.Repos))
	for id, n := range p.state.Repos {
		m[id] = Usage{Used: n, InFlight: p.flight[id], Uploaded: p.state.Uploaded[id]}
	}
	return m
}

func hexID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Layout permits canonical restic objects and their read-only listing endpoints.
// Escapes are rejected before decoding/cleaning, so an upstream cannot interpret
// a second spelling or a different repository prefix.
func Layout(r *http.Request) (string, bool) {
	path := r.URL.Path
	if r.URL.RawPath != "" && r.URL.RawPath != path || strings.ContainsAny(path, "%\\\x00") || !strings.HasPrefix(path, "/") {
		return "", false
	}
	s := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(s) < 2 || !ids.Valid(ids.BackupRepository, s[0]) {
		return "", false
	}
	ok := false
	switch len(s) {
	case 2:
		ok = s[1] == "" || s[1] == "config"
	case 3:
		if s[1] == "keys" || s[1] == "locks" || s[1] == "snapshots" || s[1] == "index" || s[1] == "data" {
			ok = hexID(s[2]) || s[2] == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead)
		}
		if s[1] == "data" && s[2] == "" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			ok = true
		}
	}
	if r.Method == http.MethodDelete {
		ok = ok && len(s) == 3 && s[1] == "locks" && hexID(s[2])
	}
	return s[0], ok
}

// StorageLayout validates backend file names, as distinct from REST wire paths
// (D104). Only packs are sharded on disk and S3; neither layout allows nesting.
func StorageLayout(repository, relative string) bool {
	if !ids.Valid(ids.BackupRepository, repository) || relative == "" || strings.HasSuffix(relative, "/") {
		return false
	}
	parts := strings.Split(relative, "/")
	if parts[0] == "data" {
		return len(parts) == 3 && hexID(parts[2]) && parts[1] == parts[2][:2]
	}
	_, ok := Layout(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/" + repository + "/" + relative}})
	return ok
}

// errContentMismatch ends an upload whose body does not hash to its object ID.
var errContentMismatch = errors.New("gatewayproxy: object content does not match its ID")

var emptyContentID = sha256.Sum256(nil)

// contentID returns the ID that a POST body to a canonical Layout path must
// hash to (T-K01, TASK-0472). restic 0.19.1 names data, index, snapshots, keys
// and locks files by the SHA-256 of their stored bytes; only config and the
// repository itself are not content-addressed. rest-server verifies this
// itself, rclone serve restic does not.
func contentID(path string) ([]byte, bool) {
	s := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(s) != 3 {
		return nil, false
	}
	id, err := hex.DecodeString(s[2])
	return id, err == nil && len(id) == sha256.Size
}

// smallestObject is the least size that restic 0.19.1 can write an object of
// this kind with. It encrypts these three as one piece, 16 bytes of nonce, the
// content and 16 bytes of MAC, and a snapshot has the 32 random bytes of its
// tree ID in it. restic crashes on a shorter file instead of reporting it, so
// one such object would stop the repository.
func smallestObject(path string) int64 {
	if s := strings.Split(strings.TrimPrefix(path, "/"), "/"); len(s) == 3 {
		switch s[1] {
		case "snapshots":
			return 64
		case "index", "locks":
			return 33
		}
	}
	return 0
}

func fits(used, reserved, length, bound int64) bool {
	return length >= 0 && used >= 0 && reserved >= 0 && used <= bound && reserved <= bound-used && length <= bound-used-reserved
}

// ServeHTTP refuses non-layout requests before forwarding. Reservations are
// persisted at their full size before the upstream sees any byte; a proxy crash
// therefore charges the full reservation, never loses an aborted upload.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(uploadMaxDuration)
	if parent, ok := r.Context().Deadline(); ok && parent.Before(deadline) {
		deadline = parent
	}
	if p.cfg.PathPrefix != "" {
		if !strings.HasPrefix(r.URL.Path, p.cfg.PathPrefix+"/") || r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path {
			refuseUnread(w, http.StatusForbidden)
			return
		}
		request := r.Clone(r.Context())
		request.URL.Path = strings.TrimPrefix(r.URL.Path, p.cfg.PathPrefix)
		request.URL.RawPath = ""
		r = request
	}
	id, ok := Layout(r)
	if !ok {
		refuseUnread(w, http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		refuseUnread(w, http.StatusMethodNotAllowed)
		return
	}
	authenticated := p.authenticate(w, r, id)
	if authenticated == nil {
		return
	}
	if r.Method != http.MethodPost {
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			refuseUnread(w, http.StatusBadRequest)
			return
		}
		p.forward.ServeHTTP(w, r)
		return
	}
	if r.ContentLength < 0 || len(r.TransferEncoding) != 0 {
		refuseUnread(w, http.StatusLengthRequired)
		return
	}
	remaining := time.Until(deadline)
	// The duration is at most six hours, keeping this integer calculation
	// bounded. Size/deadline refusals neither reserve nor create D107 evidence.
	capacity := int64(remaining/time.Millisecond) * uploadBytesPerSecond / 1000
	if remaining <= 0 || r.ContentLength > uploadMaxBytes || r.ContentLength > capacity {
		refuseUnread(w, http.StatusRequestEntityTooLarge)
		return
	}
	want, addressed := contentID(r.URL.Path)
	if addressed && r.ContentLength == 0 && !bytes.Equal(want, emptyContentID[:]) {
		// No byte could be withheld from an empty body; refuse it unforwarded.
		refuseUnread(w, http.StatusBadRequest)
		return
	}
	if r.ContentLength < smallestObject(r.URL.Path) {
		refuseUnread(w, http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	if p.credentials.hashes[id] != authenticated.hashes[id] {
		p.mu.Unlock()
		authenticationBusy(w)
		return
	}
	b, exists := p.budgets.Repositories[id]
	if !exists {
		p.mu.Unlock()
		refuseUnread(w, http.StatusForbidden)
		return
	}
	if p.failed {
		p.mu.Unlock()
		refuseUnread(w, http.StatusServiceUnavailable)
		return
	}
	limit := int64(math.MaxInt64)
	if p.budgets.MaxBytes != nil {
		limit = *p.budgets.MaxBytes
	}
	admit := !p.failed && exists && fits(p.state.Repos[id], p.flight[id], r.ContentLength, b.Bound) && fits(p.state.Used, p.total, r.ContentLength, limit) && fits(p.state.TotalUploaded, p.total, r.ContentLength, math.MaxInt64) && fits(p.state.Uploaded[id], p.flight[id], r.ContentLength, math.MaxInt64)
	if admit && p.budgets.DiskRoot != "" {
		free, err := p.freeBytes()
		if err != nil {
			p.mu.Unlock()
			refuseUnread(w, http.StatusServiceUnavailable)
			return
		}
		admit = fits(p.budgets.MinFreeBytes, p.total, r.ContentLength, free)
	}
	if !admit {
		err := p.recordRefusal(id)
		p.mu.Unlock()
		if err != nil {
			refuseUnread(w, http.StatusServiceUnavailable)
			return
		}
		refuseUnread(w, http.StatusInsufficientStorage)
		return
	}
	p.flight[id] += r.ContentLength
	p.total += r.ContentLength
	if err := p.persist(); err != nil {
		p.failed = true
		p.flight[id] -= r.ContentLength
		p.total -= r.ContentLength
		p.mu.Unlock()
		refuseUnread(w, http.StatusServiceUnavailable)
		return
	}
	p.mu.Unlock()
	// T-K01: the reservation above is durable before the freeze marker is read.
	// A panel that published the marker and then read no reservation therefore
	// knows that every later upload of this repository is refused here.
	if p.frozen(id) {
		p.mu.Lock()
		p.finish(id, r.ContentLength, 0)
		p.mu.Unlock()
		refuseUnread(w, http.StatusLocked)
		return
	}
	body := &countBody{ReadCloser: r.Body, remaining: r.ContentLength}
	if addressed {
		body.digest, body.want = sha256.New(), want
	}
	r.Body = body
	r, stop := guardUpload(w, r, body, deadline)
	p.forward.ServeHTTP(w, r)
	_ = body.Close()
	stop()
	p.mu.Lock()
	p.finish(id, r.ContentLength, body.n)
	p.mu.Unlock()
}

// finish releases an upload's reservation and charges the bytes it wrote.
// The caller holds p.mu.
func (p *Proxy) finish(id string, reserved, written int64) {
	p.flight[id] -= reserved
	p.total -= reserved
	p.state.Repos[id] += written
	p.state.Used += written
	p.state.Uploaded[id] += written
	p.state.TotalUploaded += written
	if p.pending != nil {
		if err := p.reconcileRepository(id, *p.pending); err != nil {
			p.failed = true
		}
		if p.total == 0 {
			if err := p.reset(*p.pending); err != nil {
				p.failed = true
			}
			p.pending = nil
		}
	}
	if err := p.persist(); err != nil {
		p.failed = true
	}
}

type countBody struct {
	io.ReadCloser
	mu           sync.Mutex
	close        sync.Once
	closed       bool
	failed       error
	n            int64
	remaining    int64
	progress     atomic.Int64
	readDeadline func()
	// digest hashes a content-addressed body; want is its object ID.
	digest hash.Hash
	want   []byte
}

// Read counts every byte received from the client (SPEC-0006 D87). A
// content-addressed body is hashed on the way; the read that completes it
// returns its bytes only if the body hashes to the object ID. Otherwise those
// final bytes are withheld and the read fails, so the upstream receives fewer
// bytes than Content-Length: net/http closes the upstream connection, the
// upstream's body read ends with io.ErrUnexpectedEOF, and neither rest-server
// nor rclone stores an object (T-K01, TASK-0472).
func (c *countBody) Read(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	if c.failed != nil {
		return 0, c.failed
	}
	if c.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(b)) > c.remaining {
		b = b[:c.remaining]
	}
	if c.readDeadline != nil {
		c.readDeadline()
	}
	n, err := c.ReadCloser.Read(b)
	c.n += int64(n)
	c.progress.Add(int64(n))
	c.remaining -= int64(n)
	if c.digest != nil {
		_, _ = c.digest.Write(b[:n]) // hash.Hash never returns an error
		if c.remaining == 0 && !bytes.Equal(c.digest.Sum(nil), c.want) {
			c.failed = errContentMismatch
			return 0, c.failed
		}
	}
	return n, err
}

func (c *countBody) Close() error {
	c.close.Do(func() {
		_ = c.ReadCloser.Close()
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
	})
	return nil
}

func (p *Proxy) persist() error {
	s := counters{AppliedRevision: p.state.AppliedRevision, ConfigurationID: p.state.ConfigurationID, RefusalJournalID: p.state.RefusalJournalID, RefusalSequence: p.state.RefusalSequence, Refusals: p.state.Refusals, Revision: p.state.Revision, Used: p.state.Used + p.total, Repos: map[string]int64{}, Uploaded: map[string]int64{}, TotalUploaded: p.state.TotalUploaded + p.total, Reserved: map[string]int64{}, Unreconciled: p.state.Unreconciled}
	for id, n := range p.state.Repos {
		s.Repos[id] = n + p.flight[id]
		s.Uploaded[id] = p.state.Uploaded[id] + p.flight[id]
		if p.flight[id] > 0 {
			s.Reserved[id] = p.flight[id]
		}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(p.cfg.StateFile, data, panelFile)
}
