package jsonbody_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A user has 8 MiB of JSON bodies in memory until their requests end, and all
// users 64 MiB. A body counts with the size that the client tells, or with the
// most of its route. One of up to 16 KiB needs no place, so a login never waits.
//
// Task: TASK-0753 AC-01 (S-07, S-09)
func TestAttackBodiesHavePlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const mib = 1 << 20
		places := jsonbody.NewPlaces()
		read := func(name string, size, limit int, chunked bool) (func(), error) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"a":"`+strings.Repeat("a", size-8)+`"}`))
			r.Header.Set("Content-Type", "application/json")
			if chunked {
				r.ContentLength = -1
			}
			r, done := places.For(r, name, int64(limit))
			obj, err := jsonbody.Read(r)
			if s, _ := obj["a"].(string); err == nil && len(s) != size-8 {
				t.Errorf("%d bytes", len(s))
			}
			return done, err
		}
		reads := func(name string, size, limit int, chunked bool) func() {
			t.Helper()
			done, err := read(name, size, limit, chunked)
			if err != nil {
				t.Fatalf("%s, %d bytes: %v", name, size, err)
			}
			return done
		}
		refused := func(what, name string, size int) {
			t.Helper()
			start := time.Now()
			done, err := read(name, size, 4*mib, false)
			done()
			p, _ := errors.AsType[*problem.Error](err)
			if p == nil || p.Code != apierrors.RateLimited || p.RetryAfter <= 0 || time.Since(start) != jsonbody.Wait {
				t.Errorf("%s: %v after %s", what, err, time.Since(start))
			}
		}
		var free []func()
		free = append(free, reads("a", 4*mib, 4*mib, false), reads("a", 20<<10, 4*mib, true))
		refused("a third one of 4 MiB in all", "a", 17<<10)
		reads("a", 16<<10-1, 4*mib, false)()

		free[1]() // the end of the request, and not of Read, gives the place back
		free[1]()
		for range 64 {
			free = append(free, reads("a", 64<<10, 64<<10, true))
		}
		refused("one of the same user", "a", 17<<10)
		for _, name := range []string{"b", "c", "d", "e", "f", "g", "h"} {
			free = append(free, reads(name, 4*mib, 4*mib, false), reads(name, 4*mib, 4*mib, false))
		}
		refused("the panel is full", "i", 17<<10)
		reads("i", 16<<10-1, 8<<10, false)()
		for _, done := range free {
			done()
		}
		for range 8 { // smaller than their route allows
			defer reads("i", mib, 4*mib, false)()
		}
	})
}

// A body that breaks off or is too large gives its place back, and its error is
// the one of the body.
//
// Task: TASK-0753 AC-01 (S-07)
func TestBodiesThatFail(t *testing.T) {
	places := jsonbody.NewPlaces()
	for range 20 { // twice what a user has
		for name, end := range map[string]error{
			"The request body could not be read.": io.ErrUnexpectedEOF,
			"The request body is too large.":      &http.MaxBytesError{Limit: 1},
		} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", io.MultiReader(strings.NewReader(strings.Repeat(" ", 1<<20)), failing{end}))
			r.Header.Set("Content-Type", "application/json")
			r, done := places.For(r, "a", 1<<20)
			_, err := jsonbody.Read(r)
			done()
			if p, _ := errors.AsType[*problem.Error](err); p == nil || p.Code != apierrors.BadRequest || p.Detail != name {
				t.Fatalf("%s %v", name, err)
			}
		}
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }
