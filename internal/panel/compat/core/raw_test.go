package core_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/paneltest"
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

// abortedBy reports whether f broke off its connection.
func abortedBy(f func()) (aborted bool) {
	defer func() {
		if v := recover(); v != nil {
			err, _ := v.(error)
			if aborted = errors.Is(err, http.ErrAbortHandler); !aborted {
				panic(v)
			}
		}
	}()
	f()
	return false
}

// A body that is passed on is closed in every case, or its call would count
// as running for ever. One that breaks off is a normal error while nothing of
// it is out, and never a whole answer.
//
// Task: TASK-0527 AC-05 (D26)
// Task: TASK-0698 AC-01
func TestPassedOnBodies(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("a", 100_000)
	for name, tc := range map[string]struct {
		media  string
		length int64
		from   io.Reader
		status int
		body   string
		aborts bool
	}{
		"whole":                   {"text/plain; charset=utf-8", 7, strings.NewReader("content"), 200, "content", false},
		"whole and large":         {"text/plain", 100_000, strings.NewReader(large), 200, large, false},
		"another type":            {"text/html", 8, strings.NewReader("<script>"), 500, "", false},
		"no length":               {"text/plain", -1, strings.NewReader("content"), 500, "", false},
		"shorter than its length": {"text/plain", 8, strings.NewReader("content"), 500, "", false},
		"longer than its length":  {"text/plain", 6, strings.NewReader("content"), 500, "", false},
		"it breaks off early":     {"text/plain", 7, io.MultiReader(strings.NewReader("cont"), broken{}), 500, "", false},
		"it breaks off late":      {"text/plain", 100_001, io.MultiReader(strings.NewReader(large), broken{}), 0, "", true},
		"it ends too early":       {"text/plain", 100_001, strings.NewReader(large), 0, "", true},
		"it never starts":         {"text/plain", 7, broken{}, 500, "", false},
		"nothing is in it":        {"text/plain", 0, strings.NewReader(""), 200, "", false},
	} {
		body := &closer{Reader: tc.from}
		aborted := abortedBy(func() {
			res := ask{t: t, route: "C29", query: "file=a"}.answer(func(context.Context, *core.Call) (core.Reply, error) {
				return core.Reply{Raw: &core.Raw{MediaType: tc.media, Length: tc.length, Body: body}}, nil
			})
			if res.Code != tc.status || tc.status == 200 && (res.Body.String() != tc.body || res.Header().Get("Content-Type") != tc.media || res.Header().Get("Cache-Control") != "no-store" || res.Header().Get("Content-Length") != strconv.FormatInt(tc.length, 10)) {
				t.Errorf("%s: %d %v %.200s", name, res.Code, res.Header(), res.Body)
			}
		})
		if aborted != tc.aborts || body.closed != 1 {
			t.Errorf("%s: aborted %v, closed %d times", name, aborted, body.closed)
		}
	}
}

func files(n int) compat.FileObjectList {
	list := compat.FileObjectList{Data: []compat.FileObjectItem{}}
	for i := range n {
		list.Data = append(list.Data, compat.FileObjectItem{Attributes: compat.FileObject{Name: "a<\"ü" + strconv.Itoa(i), Mode: "-rw-r--r--", ModeBits: "644", Size: int64(i), IsFile: true, Mimetype: "text/plain"}})
	}
	return list
}

// A list that is written item by item is, byte for byte, the one that is
// written as a whole. An error is a normal one as long as nothing is out, and
// then breaks the connection off; an error that the source of the items
// swallows counts as well.
//
// Task: TASK-0698 AC-01, AC-03
func TestListsItemByItem(t *testing.T) {
	t.Parallel()
	each := func(list compat.FileObjectList, end error) func(func(any) error) error {
		return func(write func(any) error) error {
			for _, item := range list.Data {
				if err := write(item); err != nil {
					return err
				}
			}
			return end
		}
	}
	for _, kind := range []compat.Dialect{compat.Pterodactyl, compat.Pelican} {
		for _, n := range []int{0, 1, 3, 5000} {
			list := files(n)
			whole, err := compat.Encode(kind, list)
			if err != nil {
				t.Fatal(err)
			}
			from := &closer{}
			res := ask{t: t, route: "C28", kind: kind}.answer(func(context.Context, *core.Call) (core.Reply, error) {
				return core.Reply{List: &core.List{Each: each(list, nil), From: from}}, nil
			})
			if res.Code != http.StatusOK || !bytes.Equal(res.Body.Bytes(), whole) || res.Header().Get("Content-Type") != "application/json" || res.Header().Get("Cache-Control") != "no-store" || from.closed != 1 {
				t.Errorf("%d items: %d %v, %d bytes instead of %d, closed %d times", n, res.Code, res.Header(), res.Body.Len(), len(whole), from.closed)
			}
			if got := res.Header().Get("Content-Length"); n < 5000 && got != strconv.Itoa(len(whole)) || n == 5000 && got != "" {
				t.Errorf("%d items: the length %q", n, got)
			}
		}
	}
	tooLarge := problem.New(apierrors.FileTooLarge, "")
	swallow := func(items ...any) func(func(any) error) error {
		return func(write func(any) error) error {
			for _, item := range items {
				_ = write(item)
			}
			return nil
		}
	}
	for name, tc := range map[string]struct {
		route  string
		reply  core.Reply
		aborts bool
	}{
		"an early error":       {"C28", core.Reply{List: &core.List{Each: each(files(3), tooLarge)}}, false},
		"a late error":         {"C28", core.Reply{List: &core.List{Each: each(files(5000), tooLarge)}}, true},
		"another item":         {"C28", core.Reply{List: &core.List{Each: swallow(files(1).Data[0], compat.FileObject{}, files(1).Data[0])}}, false},
		"no item":              {"C28", core.Reply{List: &core.List{Each: swallow(nil)}}, false},
		"a body as well":       {"C28", core.Reply{Body: files(0), List: &core.List{Each: swallow()}}, false},
		"a file as well":       {"C29", core.Reply{Raw: &core.Raw{MediaType: "text/plain", Body: &closer{Reader: strings.NewReader("")}}, List: &core.List{Each: swallow()}}, false},
		"a route with a file":  {"C29", core.Reply{List: &core.List{Each: swallow()}}, false},
		"a route with pages":   {"C01", core.Reply{List: &core.List{Each: swallow()}}, false},
		"a route with nothing": {"C31", core.Reply{List: &core.List{Each: swallow()}}, false},
	} {
		from := &closer{}
		tc.reply.List.From = from
		aborted := abortedBy(func() {
			res := ask{t: t, route: tc.route, query: "file=a"}.answer(func(context.Context, *core.Call) (core.Reply, error) { return tc.reply, nil })
			if res.Code < 400 || !strings.HasPrefix(res.Body.String(), `{"errors"`) {
				t.Errorf("%s: %d %.200s", name, res.Code, res.Body)
			}
		})
		if aborted != tc.aborts || from.closed != 1 {
			t.Errorf("%s: aborted %v, closed %d times", name, aborted, from.closed)
		}
	}
}

// What a client sees when a node is gone in the middle of a large answer: over
// HTTP/1.1 and HTTP/2 a failed transfer. A proxy that speaks HTTP/1.0 to the
// panel gets no chunks, but the length of a file, and a list that is no JSON.
//
// Task: TASK-0698 AC-01
func TestAttackCutAnswersNeverLookWhole(t *testing.T) {
	t.Parallel()
	gone := errors.New("the node is gone")
	content := strings.Repeat("a", 200_000)
	replies := map[string]func() core.Reply{
		"C29": func() core.Reply {
			return core.Reply{Raw: &core.Raw{MediaType: "text/plain", Length: 300_000, Body: io.MultiReader(strings.NewReader(content), broken{})}}
		},
		"C28": func() core.Reply {
			return core.Reply{List: &core.List{Each: func(write func(any) error) error {
				for _, item := range files(5000).Data {
					if err := write(item); err != nil {
						return err
					}
				}
				return gone
			}}}
		},
	}
	for route, reply := range replies {
		api, sent := ask{t: t, route: route, query: "file=a"}.request(func(context.Context, *core.Call) (core.Reply, error) { return reply(), nil })
		server := httptest.NewUnstartedServer(api)
		server.EnableHTTP2 = true
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
		t.Cleanup(server.Close)
		for _, major := range []int{1, 2} {
			protocols := new(http.Protocols)
			protocols.SetHTTP1(major == 1)
			protocols.SetHTTP2(major == 2)
			client := &http.Client{Transport: &http.Transport{Protocols: protocols, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the test's own server
			r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+sent.URL.RequestURI(), nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header = sent.Header.Clone()
			res, err := client.Do(r)
			if err != nil {
				t.Fatalf("%s over HTTP/%d: %v", route, major, err)
			}
			n, err := io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			client.CloseIdleConnections()
			if res.StatusCode != http.StatusOK || res.ProtoMajor != major || err == nil || n < 100_000 {
				t.Errorf("%s over HTTP/%d: %s, status %d, %d bytes, %v", route, major, res.Proto, res.StatusCode, n, err)
			}
		}

		conn, err := (&tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}}).DialContext(t.Context(), "tcp", server.Listener.Addr().String()) //nolint:gosec // the test's own server
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.0\r\nHost: x\r\nAuthorization: %s\r\n\r\n", sent.URL.RequestURI(), sent.Header.Get("Authorization")); err != nil {
			t.Fatal(err)
		}
		all, _ := io.ReadAll(conn)
		_ = conn.Close()
		head, body, _ := strings.Cut(string(all), "\r\n\r\n")
		switch {
		case !strings.Contains(head, " 200 OK") || len(body) < 100_000:
			t.Errorf("%s over HTTP/1.0: %d bytes after %s", route, len(body), head)
		case route == "C29" && !strings.Contains(head, "Content-Length: 300000"):
			t.Errorf("%s over HTTP/1.0 has no length: %s", route, head)
		case route == "C28" && json.Valid([]byte(body)):
			t.Errorf("%s over HTTP/1.0 is a whole list", route)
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

// The access log (D10) has one line for every request, also for one whose
// answer breaks off: with its key, its address and that it was cut.
//
// Task: TASK-0698 AC-01
func TestCutRequestsAreLogged(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		length int64
		status int
		cut    bool
	}{"whole": {200_000, http.StatusOK, false}, "cut": {300_000, http.StatusOK, true}, "refused": {-1, http.StatusInternalServerError, false}} {
		var logs *paneltest.Logs
		aborted := abortedBy(func() {
			ask{t: t, route: "C29", query: "file=a", change: func(f *front, _ *world) { logs = f.logs }}.answer(func(context.Context, *core.Call) (core.Reply, error) {
				return core.Reply{Raw: &core.Raw{MediaType: "text/plain", Length: tc.length, Body: strings.NewReader(strings.Repeat("a", 200_000))}}, nil
			})
		})
		var lines []map[string]any
		for line := range strings.Lines(logs.String()) {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			if entry["msg"] == "compat request" {
				lines = append(lines, entry)
			}
		}
		if aborted != tc.cut || len(lines) != 1 || lines[0]["status"] != float64(tc.status) || lines[0]["cut"] != tc.cut || lines[0]["key_id"] == "" || lines[0]["ip"] == "" {
			t.Errorf("%s: aborted %v, %v", name, aborted, lines)
		}
	}
}
