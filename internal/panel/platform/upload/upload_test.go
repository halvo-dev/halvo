package upload_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/platform/slots"
	"github.com/halvo/halvo/internal/panel/platform/upload"
)

var errLarge = errors.New("too large")

func request(t *testing.T, body io.Reader) *http.Request {
	return httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", io.NopCloser(body))
}

// Two uploads of a user and 16 of all users are in memory at the same time.
// The next one waits 5 seconds and is told to come back; small ones need no
// place, and one that failed keeps none.
//
// Task: TASK-0751 AC-02 (S-07, S-09)
func TestAttackUploadsHavePlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 100 << 10
		u := upload.NewReader()
		large := func(user string) (func(), error) {
			b, done, err := u.Read(request(t, strings.NewReader(strings.Repeat("a", limit))), user, limit, errLarge)
			if err == nil && len(b) != limit {
				t.Errorf("%d bytes", len(b))
			}
			return done, err
		}
		refused := func(what, user string) {
			t.Helper()
			start := time.Now()
			_, err := large(user)
			p, _ := errors.AsType[*problem.Error](err)
			if p == nil || p.Code != apierrors.RateLimited || p.RetryAfter <= 0 || time.Since(start) != 5*time.Second {
				t.Errorf("%s: %v after %s", what, err, time.Since(start))
			}
		}
		var release []func()
		for i := range 16 {
			done, err := large(fmt.Sprintf("usr_%d", i/2))
			if err != nil {
				t.Fatalf("upload %d: %v", i, err)
			}
			release = append(release, done)
			if i == 1 {
				refused("the third of a user", "usr_0")
			}
		}
		refused("the seventeenth of the panel", "usr_8")
		if _, done, err := u.Read(request(t, strings.NewReader(strings.Repeat("a", slots.FreeBody-1))), "usr_0", limit, errLarge); err != nil {
			t.Errorf("a small one: %v", err)
		} else {
			done()
		}

		release[0]()
		release[0]() // twice frees one place only
		for name, c := range map[string]struct {
			body io.Reader
			want error
		}{
			"one byte too much": {strings.NewReader(strings.Repeat("a", limit+1)), errLarge},
			"over the route":    {io.MultiReader(strings.NewReader(strings.Repeat("a", limit-1)), failing{&http.MaxBytesError{Limit: 1}}), errLarge},
			"cut off":           {io.MultiReader(strings.NewReader(strings.Repeat("a", limit-1)), failing{io.ErrUnexpectedEOF}), problem.New(apierrors.BadRequest, "")},
		} {
			b, done, err := u.Read(request(t, c.body), "usr_0", limit, errLarge)
			if b != nil || problem.CodeOf(err) != problem.CodeOf(c.want) || errors.Is(c.want, errLarge) != errors.Is(err, errLarge) {
				t.Errorf("%s: %d bytes, %v", name, len(b), err)
			}
			done()
		}
		done, err := large("usr_0")
		if err != nil {
			t.Errorf("after the failed ones: %v", err)
		}
		refused("the third again", "usr_0")
		done()
		for _, leave := range release[1:] {
			leave()
		}
	})
}

// Two more uploads of a user wait. One more is told at once to come back, and
// the ones that wait get the places that become free.
//
// Task: TASK-0751 AC-02 (S-07, S-09)
func TestAttackFewUploadsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 100 << 10
		u := upload.NewReader()
		large := func() (func(), error) {
			_, done, err := u.Read(request(t, strings.NewReader(strings.Repeat("a", limit))), "usr", limit, errLarge)
			return done, err
		}
		var release []func()
		for range 2 {
			done, err := large()
			if err != nil {
				t.Fatal(err)
			}
			release = append(release, done)
		}
		got := make(chan error, 2)
		for range 2 {
			go func() {
				done, err := large()
				done()
				got <- err
			}()
		}
		synctest.Wait()
		start := time.Now()
		for range 3 {
			if _, err := large(); problem.CodeOf(err) != apierrors.RateLimited || time.Since(start) != 0 {
				t.Errorf("one more: %v after %s", err, time.Since(start))
			}
		}
		for _, done := range release {
			done()
		}
		for range 2 {
			if err := <-got; err != nil {
				t.Errorf("one that waited: %v", err)
			}
		}
	})
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }
