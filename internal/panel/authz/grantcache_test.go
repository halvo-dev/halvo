package authz

import (
	"context"
	"testing"
)

type otherKey struct{}

// TASK-0228 (PANEL-03): WithGrantCache keeps a request's cache, so it can
// never give a locked check fresh grants; WithoutGrantCache hides that
// cache and keeps every other value of the context.
func TestWithoutGrantCache(t *testing.T) {
	req := WithGrantCache(context.WithValue(context.Background(), otherKey{}, "kept"))
	c := cacheFrom(req)
	if c == nil {
		t.Fatal("no request cache")
	}
	if cacheFrom(WithGrantCache(req)) != c {
		t.Fatal("WithGrantCache replaced an existing cache")
	}
	fresh := WithoutGrantCache(req)
	if cacheFrom(fresh) != nil {
		t.Fatal("WithoutGrantCache kept the request cache")
	}
	if fresh.Value(otherKey{}) != "kept" {
		t.Fatal("WithoutGrantCache dropped another context value")
	}
	if cacheFrom(WithGrantCache(fresh)) == nil || cacheFrom(WithGrantCache(fresh)) == c {
		t.Fatal("a cache installed after WithoutGrantCache must be a new one")
	}
	if plain := context.Background(); WithoutGrantCache(plain) != plain {
		t.Fatal("WithoutGrantCache wrapped a context without a cache")
	}
}
