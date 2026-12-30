package core_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// A file that the node does not have is the recorded 500 of the file routes,
// and a server or another resource that the panel does not have stays a 404.
// Any other refusal of the node keeps its row of the error table.
//
// Task: TASK-0527 AC-04, AC-05 (D23, D26)
func TestRefusalsOfANode(t *testing.T) {
	t.Parallel()
	notFound := problem.New(apierrors.NotFound, "")
	for _, route := range []string{"C28", "C29", "C31", "C32", "C34", "C35", "C36", "C38"} {
		for name, tc := range map[string]struct {
			err    error
			status int
			code   string
		}{
			"file":      {&datapath.Refusal{Err: notFound}, http.StatusInternalServerError, "HttpException"},
			"server":    {notFound, http.StatusNotFound, "NotFoundHttpException"},
			"condition": {core.Fail(&datapath.Refusal{Err: notFound}, compat.ConditionRouteNotFound, compat.ErrorValues{Route: "x"}), http.StatusNotFound, "NotFoundHttpException"},
			"too large": {&datapath.Refusal{Err: problem.New(apierrors.FileTooLarge, "")}, 0, ""},
		} {
			for _, dialect := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
				want := tc
				if want.status == 0 {
					answer, err := compat.AnswerTo(dialect, apierrors.FileTooLarge, "", route, compat.ErrorValues{})
					if err != nil {
						t.Fatal(err)
					}
					want.status, want.code = answer.Status, answer.Code
				}
				status, body, err := core.FailureAnswer(dialect, route, tc.err)
				if err != nil || status != want.status || body.Errors[0].Code != want.code {
					t.Errorf("%s: %s: %d %+v (%v)", route, name, status, body, err)
				}
			}
		}
	}
}

// closer is the body of an answer that the handler passes on.
type closer struct {
	io.Reader
	closed int
}

func (c *closer) Close() error {
	c.closed++
	return nil
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("the node is gone") }

// A body that is passed on is closed in every case, or its call would count
// as running for ever. One that breaks off is never a whole answer.
//
// Task: TASK-0527 AC-05 (D26)
func TestPassedOnBodies(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		media  string
		from   io.Reader
		status int
		body   string
		aborts bool
	}{
		"whole":            {"text/plain; charset=utf-8", strings.NewReader("content"), 200, "content", false},
		"another type":     {"text/html", strings.NewReader("<script>"), 500, "", false},
		"it breaks off":    {"text/plain", io.MultiReader(strings.NewReader("cont"), broken{}), 0, "", true},
		"it never starts":  {"text/plain", broken{}, 0, "", true},
		"nothing is in it": {"text/plain", strings.NewReader(""), 200, "", false},
	} {
		body := &closer{Reader: tc.from}
		aborted := false
		func() {
			defer func() {
				if v := recover(); v != nil {
					err, _ := v.(error)
					if aborted = errors.Is(err, http.ErrAbortHandler); !aborted {
						panic(v)
					}
				}
			}()
			res := ask{t: t, route: "C29", query: "file=a"}.answer(func(context.Context, *core.Call) (core.Reply, error) {
				return core.Reply{Raw: &core.Raw{MediaType: tc.media, Body: body}}, nil
			})
			if res.Code != tc.status || tc.status == 200 && (res.Body.String() != tc.body || res.Header().Get("Content-Type") != tc.media || res.Header().Get("Cache-Control") != "no-store") {
				t.Errorf("%s: %d %v %s", name, res.Code, res.Header(), res.Body)
			}
		}()
		if aborted != tc.aborts || body.closed != 1 {
			t.Errorf("%s: aborted %v, closed %d times", name, aborted, body.closed)
		}
	}
}

// The handler of files/write gets the length that the node needs, or -1.
func TestLengthOfAFile(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body   io.Reader
		length int64
	}{
		"known": {strings.NewReader("content"), 7}, "none": {nil, 0}, "unknown": {io.MultiReader(strings.NewReader("content")), -1},
	} {
		got := int64(-2)
		ask{t: t, route: "C33", query: "file=a", media: "text/plain", body: tc.body}.answer(func(_ context.Context, call *core.Call) (core.Reply, error) {
			got = call.RawLength
			return core.Reply{}, core.NotImplemented()
		})
		if got != tc.length {
			t.Errorf("%s: %d", name, got)
		}
	}
}
