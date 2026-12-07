package gatewayproxy

import (
	"bufio"
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/halvo/halvo/internal/shared/ids"
)

const authWait = 2 * time.Second

// A public, non-secret bcrypt hash at the same cost as panel-issued entries.
// Unknown usernames still perform a comparison, but can never authenticate.
const dummyHash = "$2a$10$XajjQvNhvvRt5GSeFk1xFeyqRrsxkhBkUiQeg0dt.wU1qD4aFDcga"

var errAuthBusy = errors.New("gatewayproxy: authentication busy")

type authKey struct{ username, hash string }

type cachedAuthentication struct {
	key    authKey
	digest [sha256.Size]byte
}

// Cache/work bounds survive credential-generation reloads. Active hashes keep
// an old in-flight verification from reinserting a revoked credential.
type authCache struct {
	mu       sync.Mutex
	cache    map[authKey]*list.Element
	lru      list.List
	active   map[string]string
	capacity int
}

type credentials struct {
	*authCache
	hashes    map[string]string
	verifying chan struct{}
	compare   func([]byte, []byte) error
}

func (c *authCache) retain(hashes map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active, c.capacity = hashes, len(hashes)
	if c.cache == nil {
		c.cache = map[authKey]*list.Element{}
	}
	for key, element := range c.cache {
		if hashes[key.username] != key.hash {
			c.lru.Remove(element)
			delete(c.cache, key)
		}
	}
}

func (c *authCache) get(key authKey, digest [sha256.Size]byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.cache[key]
	if !ok {
		return false
	}
	entry, valid := element.Value.(cachedAuthentication)
	if !valid {
		return false
	}
	if subtle.ConstantTimeCompare(digest[:], entry.digest[:]) != 1 {
		return false
	}
	c.lru.MoveToFront(element)
	return true
}

func (c *authCache) put(key authKey, digest [sha256.Size]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capacity == 0 || c.active[key.username] != key.hash {
		return
	}
	if element, ok := c.cache[key]; ok {
		c.lru.MoveToFront(element)
		return
	}
	for len(c.cache) >= c.capacity {
		oldest := c.lru.Back()
		entry, valid := oldest.Value.(cachedAuthentication)
		if !valid {
			return
		}
		delete(c.cache, entry.key)
		c.lru.Remove(oldest)
	}
	c.cache[key] = c.lru.PushFront(cachedAuthentication{key, digest})
}

func readCredentials(cfg Config) (*credentials, error) {
	path := cfg.HtpasswdFile
	if path == "" {
		path = filepath.Join(filepath.Dir(cfg.BudgetsFile), "htpasswd")
	}
	f, err := os.Open(path) //nolint:gosec // operator-owned gateway htpasswd file
	if err != nil {
		return nil, errors.New("gatewayproxy: cannot read credentials")
	}
	defer func() { _ = f.Close() }()
	const maxBytes = 2 << 20
	limited := &io.LimitedReader{R: f, N: maxBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 256), 256)
	c := &credentials{authCache: &authCache{}, hashes: map[string]string{}, verifying: make(chan struct{}, 4), compare: bcrypt.CompareHashAndPassword}
	for scanner.Scan() {
		user, hash, ok := strings.Cut(scanner.Text(), ":")
		cost, err := bcrypt.Cost([]byte(hash))
		if !ok || !ids.Valid(ids.BackupRepository, user) || len(hash) != 60 || err != nil || cost > 12 || len(c.hashes) >= 10000 || c.hashes[user] != "" {
			return nil, errors.New("gatewayproxy: invalid credentials")
		}
		c.hashes[user] = hash
	}
	if scanner.Err() != nil || limited.N <= 0 {
		return nil, errors.New("gatewayproxy: invalid credentials")
	}
	c.retain(c.hashes)
	return c, nil
}

func (c *credentials) verify(ctx context.Context, user, password string) (bool, error) {
	hash, exists := c.hashes[user]
	if len(password) > 72 {
		return false, nil
	}
	if !exists {
		hash = dummyHash
	}
	key := authKey{user, hash}
	digest := sha256.Sum256([]byte(password))
	if exists && c.get(key, digest) {
		return true, nil
	}
	timer := time.NewTimer(authWait)
	defer timer.Stop()
	select {
	case c.verifying <- struct{}{}:
		defer func() { <-c.verifying }()
	case <-timer.C:
		return false, errAuthBusy
	case <-ctx.Done():
		return false, ctx.Err()
	}
	// A queued request may have been verified by another request meanwhile.
	if exists && c.get(key, digest) {
		return true, nil
	}
	err := c.compare([]byte(hash), []byte(password))
	if !exists || err != nil {
		return false, nil
	}
	c.put(key, digest)
	return true, nil
}

// authenticate returns the exact hash generation checked, so upload admission
// can reject a credential whose generation was revoked during bcrypt work.
func (p *Proxy) authenticate(w http.ResponseWriter, r *http.Request, repo string) *credentials {
	user, password, ok := r.BasicAuth()
	if ok && user != repo {
		refuseUnread(w, http.StatusForbidden)
		return nil
	}
	p.mu.Lock()
	c := p.credentials
	p.mu.Unlock()
	valid := false
	var err error
	if ok {
		valid, err = c.verify(r.Context(), user, password)
	}
	if err != nil {
		authenticationBusy(w)
		return nil
	}
	if !valid {
		w.Header().Set("WWW-Authenticate", `Basic realm="halvo-backups"`)
		refuseUnread(w, http.StatusUnauthorized)
		return nil
	}
	return c
}

func authenticationBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	refuseUnread(w, http.StatusServiceUnavailable)
}

func refuseUnread(w http.ResponseWriter, status int) {
	// Prevent net/http's keep-alive drain from reading an unaccepted body or
	// waiting on an unauthenticated trickle after the handler returns.
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	w.WriteHeader(status)
}
