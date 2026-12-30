package core

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/auth"
	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// Config are the dependencies of the API.
type Config struct {
	Logger *slog.Logger
	Clock  clock.Clock
	// Settings are read for every request.
	Settings Settings
	// Handlers answer the mapped routes by their ID.
	Handlers map[string]HandlerFunc

	Keys       Keys
	Failures   Failures
	Authz      *authz.Authorizer
	Identities Identities
	Servers    Servers
	// Maintenance reports whether the panel is updating itself.
	Maintenance func() bool
	// PublicURL is the configured address of the panel.
	PublicURL func(ctx context.Context) (*url.URL, error)
	// MaxAnswerBytes bounds one answer in JSON; 0 is 32 MiB. A test sets it.
	MaxAnswerBytes int
}

// Settings are the settings of the compatible API (D37) and the request
// limits per key and minute, which it shares with the native API (D9).
type Settings interface {
	Enabled(ctx context.Context) (bool, error)
	Origins(ctx context.Context) ([]string, error)
	RateLimit(ctx context.Context, client bool) (int, error)
}

// API answers the requests of both dialects.
type API struct {
	cfg    Config
	router *Router
	bodies *bodies
}

// New checks that every mapped route has exactly one handler and that
// something checks each of its permissions.
func New(cfg Config) (*API, error) {
	if cfg.Logger == nil || cfg.Clock == nil || cfg.Settings == nil || cfg.Keys == nil || cfg.Failures == nil || cfg.Authz == nil ||
		cfg.Identities == nil || cfg.Servers == nil || cfg.Maintenance == nil || cfg.PublicURL == nil {
		return nil, errors.New("compat: missing dependency")
	}
	routes := compat.Routes()
	router, err := NewRouter(routes)
	if err != nil {
		return nil, err
	}
	mapped := map[string]bool{}
	for i := range routes {
		r := &routes[i]
		if err := checkable(r); err != nil {
			return nil, err
		}
		if r.Mapping == compat.NotApplicable {
			continue
		}
		mapped[r.ID] = true
		if cfg.Handlers[r.ID] == nil {
			return nil, fmt.Errorf("compat: route %s has no handler", r.ID)
		}
	}
	for id := range cfg.Handlers {
		if !mapped[id] {
			return nil, fmt.Errorf("compat: handler for %s, which is not a mapped route", id)
		}
	}
	cfg.MaxAnswerBytes = cmp.Or(cfg.MaxAnswerBytes, maxAnswerBytes)
	return &API{cfg: cfg, router: router, bodies: newBodies()}, nil
}

// Wrap puts the dispatcher in front of the native API (D1): a request under
// the two shared prefixes with a compatible key goes to the API of that key's
// dialect, a preflight that asks for one is answered here (D4), and everything
// else goes to native unchanged.
func (a *API) Wrap(native http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Covers(r.URL.Path) {
			if presented, ok := Detect(r.Header); ok {
				a.serve(w, r, presented)
				return
			}
			if r.Method == http.MethodOptions && a.preflight(w, r) {
				return
			}
		}
		native.ServeHTTP(w, r)
	})
}

// serve answers a request with a compatible key and logs it (D10): never its
// query, which can hold a token.
func (a *API) serve(w http.ResponseWriter, r *http.Request, presented Presented) {
	match := a.router.Match(presented.Dialect, r.Method, r.URL.EscapedPath())
	httpserver.REST(limitsOf(match.Route))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := a.cfg.Clock.Now()
		ctx := authz.WithGrantCache(r.Context())
		call := &Call{Dialect: presented.Dialect, path: "/" + strings.Trim(r.URL.EscapedPath(), "/"), publicURL: a.cfg.PublicURL, authz: a.cfg.Authz, maxAnswer: a.cfg.MaxAnswerBytes}
		status, cut := 0, true
		defer func() { // also when stream breaks off with a panic
			if cut {
				status = call.sent
			}
			a.cfg.Logger.LogAttrs(ctx, slog.LevelInfo, "compat request", slog.String("route", call.template()), slog.String("method", r.Method),
				slog.Int("status", status), slog.Bool("cut", cut), slog.Duration("duration", a.cfg.Clock.Now().Sub(start)), slog.String("key_id", call.Key.ID),
				slog.String("ip", authhttp.ClientIP(r).String()))
		}()
		status, err := a.answer(ctx, w, r, presented, match, call)
		if err != nil {
			status = a.writeFailure(ctx, w, call, err)
		}
		cut = false
	})).ServeHTTP(w, r)
}

// The deadlines of a request: a handler waits up to 30 seconds for the node
// (D30), and up to 300 for an archive (D26).
const (
	deadline        = 45 * time.Second
	archiveDeadline = 320 * time.Second
)

func limitsOf(route *compat.Route) httpserver.RouteLimits {
	limits := httpserver.RouteLimits{MaxBodyBytes: maxBody, Deadline: deadline}
	if route == nil {
		return limits
	}
	switch route.ID {
	case "C33": // files/write
		limits.MaxBodyBytes = maxWriteBody
	case "C34", "C35": // files/compress, files/decompress
		limits.Deadline = archiveDeadline
	}
	return limits
}

// answer writes the answer of a request and returns its status, or returns
// why there is none. The order is the one of the upstream panels: the form of
// the key, the route, the key, the server, the permissions, the request.
func (a *API) answer(ctx context.Context, w http.ResponseWriter, r *http.Request, presented Presented, match Match, call *Call) (int, error) {
	if err := a.allowOrigin(ctx, w, r); err != nil {
		return 0, err
	}
	enabled, err := a.cfg.Settings.Enabled(ctx)
	switch {
	case err != nil:
		return 0, err
	case !enabled:
		return 0, errUnauthenticated
	case presented.Key.IsZero():
		return 0, a.refuseKey(ctx, authhttp.ClientIP(r))
	}
	if match.Route == nil {
		return 0, noRoute(w, r, match)
	}
	call.Route, call.Params = match.Route, match.Params
	key, err := a.authenticate(ctx, w, r, presented, match.Route)
	if err != nil {
		return 0, err
	}
	call.Key, call.Subject = key, subjectOf(key)
	ctx = auth.WithAPIKey(ctx, key)
	ctx = authz.WithSubject(ctx, call.Subject)
	ctx = authz.WithClient(ctx, authz.Client{IP: authhttp.ClientIP(r), UserAgent: r.UserAgent()})
	if err := a.showLimit(ctx, w, match.Route); err != nil {
		return 0, err
	}
	if a.cfg.Maintenance() {
		return 0, Updating()
	}
	if match.Route.Mapping == compat.NotApplicable {
		return 0, problem.New(match.Route.Refusal, "")
	}
	if err := a.authorize(ctx, call); err != nil {
		return 0, err
	}
	body := a.bodies.body(ctx, call.Subject.UserID, r.Body)
	defer body.close()
	if err := call.readRequest(ctx, r, body); err != nil {
		return 0, err
	}
	reply, err := a.cfg.Handlers[match.Route.ID](ctx, call)
	if err != nil {
		return 0, err
	}
	return match.Route.Status, a.reply(w, call, reply)
}

// noRoute is the answer to a path that the dialect does not have, or not with
// this method (D3).
func noRoute(w http.ResponseWriter, r *http.Request, match Match) error {
	const shown = 256
	path := strings.Trim(r.URL.EscapedPath(), "/")
	path = path[:min(len(path), shown)]
	if len(match.Methods) == 0 {
		return fail(apierrors.NotFound, compat.ConditionRouteNotFound, compat.ErrorValues{Route: path})
	}
	allowed := strings.Join(match.Methods, ", ")
	w.Header().Set("Allow", allowed)
	return fail(apierrors.BadRequest, compat.ConditionMethodNotAllowed,
		compat.ErrorValues{Route: path, Method: r.Method, Methods: allowed})
}

// reply writes what a handler answered, in the shape that the contract gives
// the route.
func (a *API) reply(w http.ResponseWriter, call *Call, reply Reply) error {
	route := call.Route
	if reply.Raw != nil {
		if body, ok := reply.Raw.Body.(io.Closer); ok {
			defer func() { _ = body.Close() }()
		}
	}
	if reply.List != nil && reply.List.From != nil {
		defer func() { _ = reply.List.From.Close() }()
	}
	if reply.List != nil && reply.Raw == nil && reply.Body == nil {
		return a.replyList(w, call, reply.List)
	}
	if reply.List != nil || (reply.Raw != nil) != (len(route.RawResponse) > 0) || reflect.TypeOf(reply.Body) != reflect.TypeOf(route.Response) {
		return fmt.Errorf("compat: the answer of route %s is %T", route.ID, reply.Body)
	}
	switch {
	case reply.Raw != nil:
		return a.replyRaw(w, call, reply.Raw)
	case reply.Body == nil:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(route.Status)
		return nil
	}
	if call.bare || !answerFits(call.Dialect, reply.Body, call.maxAnswer) {
		if !call.writes() {
			return errListTooLarge
		}
		reply.Body = withoutIncludes(route.Resource, reply.Body)
	}
	raw, err := compat.Encode(call.Dialect, reply.Body)
	if err != nil {
		return err
	}
	write(w, route.Status, raw)
	return nil
}

func (a *API) replyRaw(w http.ResponseWriter, call *Call, raw *Raw) error {
	route := call.Route
	media, _, _ := strings.Cut(raw.MediaType, ";")
	switch {
	case !slices.Contains(route.RawResponse, media):
		return fmt.Errorf("compat: route %s does not answer %s", route.ID, media)
	case raw.Length < 0:
		return fmt.Errorf("compat: an answer of route %s has no length", route.ID)
	}
	return a.stream(w, call, raw.MediaType, raw.Length, func(out io.Writer) error {
		n, err := io.Copy(out, io.LimitReader(raw.Body, raw.Length+1))
		if err == nil && n != raw.Length {
			err = fmt.Errorf("compat: an answer of route %s has another length than it says", route.ID)
		}
		return err
	})
}

// replyList writes a list as compat.Encode writes the whole one.
func (a *API) replyList(w http.ResponseWriter, call *Call, list *List) error {
	route := call.Route
	item, err := itemOf(route)
	if err != nil {
		return err
	}
	frame, err := compat.Encode(call.Dialect, route.Response)
	if err != nil {
		return err
	}
	head, ok := bytes.CutSuffix(frame, []byte("]}"))
	if !ok {
		return fmt.Errorf("compat: the answer of route %s does not end with its items", route.ID)
	}
	return a.stream(w, call, "application/json", -1, func(out io.Writer) error {
		if _, err := out.Write(head); err != nil {
			return err
		}
		var failed error // counts also if Each goes on after it
		separator := ""
		err := list.Each(func(v any) error {
			if failed != nil {
				return failed
			}
			var raw []byte
			if reflect.TypeOf(v) != item {
				failed = fmt.Errorf("compat: an item of route %s is %T", route.ID, v)
			} else if raw, failed = compat.Encode(call.Dialect, v); failed == nil {
				_, failed = fmt.Fprintf(out, "%s%s", separator, raw)
			}
			separator = ","
			return failed
		})
		if err = cmp.Or(failed, err); err != nil {
			return err
		}
		_, err = io.WriteString(out, "]}")
		return err
	})
}

// itemOf returns the type of the items of a route whose answer is a list
// without pages: an object with data and nothing else that varies.
func itemOf(route *compat.Route) (reflect.Type, error) {
	if t := reflect.TypeOf(route.Response); t != nil && t.Kind() == reflect.Struct && t.NumField() == 2 {
		if data := t.Field(1); data.Name == "Data" && data.Type.Kind() == reflect.Slice {
			return data.Type.Elem(), nil
		}
	}
	return nil, fmt.Errorf("compat: the answer of route %s is no list without pages", route.ID)
}

// early is how much of an answer is ready before its status goes out.
const early = 32 << 10

// stream writes an answer while it is made, of length bytes or, with -1, of an
// unknown size. An error before the status is out is returned and answered as
// any other. After that the connection breaks off, so that the client never
// takes a part for the whole.
func (a *API) stream(w http.ResponseWriter, call *Call, media string, length int64, body func(io.Writer) error) error {
	route := call.Route
	started := false
	start := func(length int64) {
		started, call.sent = true, route.Status
		h := w.Header()
		h.Set("Content-Type", media)
		h.Set("Cache-Control", "no-store")
		if length >= 0 {
			h.Set("Content-Length", strconv.FormatInt(length, 10))
		}
		w.WriteHeader(route.Status)
	}
	out := bufio.NewWriterSize(writerFunc(func(p []byte) (int, error) {
		if !started {
			start(length)
		}
		return w.Write(p)
	}), early)
	err := body(out)
	if err == nil {
		if !started {
			start(int64(out.Buffered()))
		}
		err = out.Flush()
	}
	if err != nil && started {
		a.cfg.Logger.LogAttrs(context.Background(), slog.LevelWarn, "compat answer cut", slog.String("route", route.ID), slog.String("error", err.Error()))
		panic(http.ErrAbortHandler)
	}
	return err
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// allowOrigin lets a browser at a listed origin read the answer (D4). There
// is never a wildcard and never a credential.
func (a *API) allowOrigin(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	w.Header().Add("Vary", "Origin")
	listed, err := a.listed(ctx, r)
	if listed {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	return err
}

func (a *API) listed(ctx context.Context, r *http.Request) (bool, error) {
	if len(r.Header.Values("Origin")) != 1 {
		return false, nil
	}
	origins, err := a.cfg.Settings.Origins(ctx)
	return slices.Contains(origins, r.Header.Get("Origin")), err
}

// preflightAge is how long a browser may keep the answer to a preflight.
const preflightAge = 10 * time.Minute

// preflight answers an OPTIONS request that asks for the Authorization header
// from a listed origin (D4). It reports false for every other one, which then
// gets the native answer.
func (a *API) preflight(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") == "" || !asksForAuthorization(r.Header) {
		return false
	}
	allowed := a.router.Methods(r.URL.EscapedPath())
	if len(allowed) == 0 {
		return false
	}
	ctx := r.Context()
	enabled, err := a.cfg.Settings.Enabled(ctx)
	listed := false
	if err == nil && enabled {
		listed, err = a.listed(ctx, r)
	}
	if err != nil {
		a.cfg.Logger.LogAttrs(ctx, slog.LevelError, "compat preflight failed", slog.String("error", err.Error()))
		return false
	}
	if !listed {
		return false
	}
	h := w.Header()
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	h.Set("Access-Control-Allow-Methods", strings.Join(allowed, ", "))
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept")
	h.Set("Access-Control-Max-Age", fmt.Sprint(int(preflightAge.Seconds())))
	w.WriteHeader(http.StatusNoContent)
	return true
}

func asksForAuthorization(h http.Header) bool {
	for _, value := range h.Values("Access-Control-Request-Headers") {
		for name := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(name), "Authorization") {
				return true
			}
		}
	}
	return false
}
