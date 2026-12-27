package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/shared/backoff"
	"github.com/halvo/halvo/test/compat/redact"
)

// maxAnswer bounds one recorded answer.
const maxAnswer = 4 << 20

// Runner records the cases of one dialect against one fresh panel.
type Runner struct {
	Dialect Dialect
	// Panel and Hook are the base URLs of the panel and of stack/hook.php.
	Panel, Hook string
	HookToken   string
	// Out receives the unredacted fixtures.
	Out string
	// NodeDir is shared with the container of the node: writing config.yml
	// there starts Wings.
	NodeDir string
	// Target is the listen address of the stand-in for a transfer target,
	// empty for none.
	Target string
	Client *http.Client
	Log    io.Writer
	// Vars holds the generated keys and passwords and every saved value.
	Vars map[string]any

	recorded map[string]bool
}

// Run executes the steps in order. A step with an unexpected answer is
// logged and the run goes on, so one recording shows every problem.
func (r *Runner) Run(ctx context.Context, steps []*Step) error {
	r.recorded = map[string]bool{}
	failed := 0
	for i, s := range steps {
		if err := r.step(ctx, s); err != nil {
			failed++
			msg, _ := redact.Text(err.Error())
			_, _ = fmt.Fprintf(r.Log, "FAIL %d %s/%s %s %s: %s\n", i, s.ID, s.Case, s.Method, s.Path, msg)
			if s.Case == "" {
				_, _ = fmt.Fprintln(r.Log, "     (a preparing step: later failures may follow from it)")
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	_, _ = fmt.Fprintf(r.Log, "%s: %d fixtures recorded, %d steps failed\n", r.Dialect, len(r.recorded), failed)
	if failed > 0 {
		return fmt.Errorf("%d steps failed", failed)
	}
	return nil
}

type answer struct {
	status int
	header http.Header
	body   any
	text   string
	isJSON bool
}

func (r *Runner) step(ctx context.Context, s *Step) (err error) {
	if err := r.hook(ctx, s.Hook); err != nil {
		return err
	}
	if len(s.After) > 0 {
		defer func() { err = errors.Join(err, r.hook(ctx, s.After)) }()
	}
	if s.Path == "" {
		return nil
	}
	path, err := expand(s.Path, r.Vars)
	if err != nil {
		return err
	}
	body := s.Raw
	var shown any
	if s.Body != nil {
		if shown, err = resolve(s.Body, r.Vars); err != nil {
			return err
		}
		if body, err = json.Marshal(shown); err != nil {
			return err
		}
		if shown, err = redact.Decode(body); err != nil {
			return err
		}
	}
	var a answer
	deadline := time.Now().Add(4 * time.Minute)
	for tries := 0; ; tries++ {
		if s.Repeat != 0 {
			if a, err = r.burst(ctx, s, path, body); err != nil {
				return err
			}
			break
		}
		if a, err = r.send(ctx, s, path, body); err != nil {
			return err
		}
		if a.status == http.StatusTooManyRequests && !s.accepts(a.status) {
			// The general limit of the panel: start over with a fresh one.
			if err := r.hook(ctx, []Op{clearLimits}); err != nil {
				return err
			}
			if tries < 5 {
				continue
			}
		}
		if s.Until[0] == "" || a.status >= 500 && !s.accepts(a.status) && tries > 60 {
			break
		}
		got := "<none>"
		if v, ok := lookup(a.body, s.Until[0]); ok {
			got = textOf(v)
		}
		if got == s.Until[1] || time.Now().After(deadline) {
			if got != s.Until[1] {
				return fmt.Errorf("%s is still %q", s.Until[0], got)
			}
			break
		}
		if !backoff.Wait(ctx, time.Second) {
			return ctx.Err()
		}
	}
	if s.Case != "" {
		if err := r.write(s, path, shown, a); err != nil {
			return err
		}
	}
	if s.Repeat != 0 && a.status != s.Repeat || s.Repeat == 0 && !s.accepts(a.status) {
		detail := a.text
		if a.isJSON {
			b, _ := json.Marshal(a.body)
			detail = string(b)
		}
		return fmt.Errorf("status %d: %.600s", a.status, detail)
	}
	for name, p := range s.Save {
		v, ok := lookup(a.body, p)
		if !ok {
			b, _ := json.Marshal(a.body)
			return fmt.Errorf("the answer has no %s: %.300s", p, b)
		}
		r.Vars[name] = v
	}
	return nil
}

// burst sends the request from a few clients at once until one gets the
// awaited status; the general limit counts per minute, so it has to be fast.
func (r *Runner) burst(ctx context.Context, s *Step, path string, body []byte) (answer, error) {
	type result struct {
		answer
		err error
	}
	var last result
	for range 150 {
		results := make(chan result, 6)
		for range cap(results) {
			go func() {
				a, err := r.send(ctx, s, path, body)
				results <- result{a, err}
			}()
		}
		done := false
		for range cap(results) {
			got := <-results
			if got.err != nil {
				return answer{}, got.err
			}
			if !done {
				last, done = got, got.status == s.Repeat
			}
		}
		if done {
			break
		}
	}
	return last.answer, nil
}

func (r *Runner) send(ctx context.Context, s *Step, path string, body []byte) (answer, error) {
	req, err := http.NewRequestWithContext(ctx, s.Method, r.Panel+"/api/"+path, bytes.NewReader(body))
	if err != nil {
		return answer{}, err
	}
	for k, v := range r.headers(s, len(body) > 0) {
		req.Header.Set(k, v)
	}
	if s.Key != "" {
		k, ok := r.Vars["key_"+s.Key].(string)
		if !ok {
			return answer{}, fmt.Errorf("no key %q", s.Key)
		}
		req.Header.Set("Authorization", "Bearer "+k)
	}
	res, err := r.Client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return answer{}, err
	}
	a := answer{status: res.StatusCode, header: res.Header}
	if v, err := redact.Decode(data); err == nil && strings.Contains(res.Header.Get("Content-Type"), "json") {
		a.body, a.isJSON = v, true
	} else {
		a.text = string(data)
	}
	return a, nil
}

func (r *Runner) headers(s *Step, hasBody bool) map[string]string {
	h := map[string]string{"Accept": "application/json"}
	if s.Accept != "" {
		h["Accept"] = s.Accept
	}
	if hasBody {
		h["Content-Type"] = "application/json"
		if s.ID == "C33" && s.Body == nil {
			h["Content-Type"] = "text/plain"
		}
	}
	return h
}

// Fixture is the file format: one request and its answer.
func (r *Runner) write(s *Step, path string, body any, a answer) error {
	p, query, _ := strings.Cut(path, "?")
	req := obj{"method": s.Method, "path": "/api/" + p, "headers": map[string]any{}}
	for k, v := range r.headers(s, body != nil || s.Raw != nil) {
		req["headers"].(map[string]any)[strings.ToLower(k)] = v
	}
	if query != "" {
		req["query"] = query
	}
	if s.Key != "" {
		req["headers"].(map[string]any)["authorization"] = "Bearer " + textOf(r.Vars["key_"+s.Key])
	}
	switch {
	case body != nil:
		req["body"] = body
	case len(s.Raw) > 4096:
		req["body_bytes"] = len(s.Raw)
	case s.Raw != nil:
		req["body_text"] = string(s.Raw)
	}
	res := obj{"status": a.status, "headers": headerSubset(a.header)}
	switch {
	case a.isJSON:
		res["body"] = a.body
	case a.text != "":
		res["body_text"] = a.text
	}
	f := obj{"dialect": r.Dialect.Dir(), "id": s.ID, "case": s.Case, "request": req, "response": res}
	if s.Row != "" {
		f["error_row"] = s.Row
	}
	name := s.ID + "/" + s.Case
	if r.recorded[name] {
		return fmt.Errorf("case %s is recorded twice", name)
	}
	r.recorded[name] = true
	// Through JSON once, so that the file has the plain types only.
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	v, err := redact.Decode(data)
	if err != nil {
		return err
	}
	if data, err = redact.Encode(v); err != nil {
		return err
	}
	file := filepath.Join(r.Out, r.Dialect.Dir(), s.ID, s.Case+".json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// hook sends operations to stack/hook.php inside the panel container. A
// saved result ends a request, because the next operation may need it.
func (r *Runner) hook(ctx context.Context, ops []Op) error {
	for len(ops) > 0 {
		n := slices.IndexFunc(ops, func(op Op) bool { return op.Save != "" }) + 1
		if n == 0 {
			n = len(ops)
		}
		if err := r.hookOnce(ctx, ops[:n]); err != nil {
			return err
		}
		ops = ops[n:]
	}
	return nil
}

func (r *Runner) hookOnce(ctx context.Context, ops []Op) error {
	send := make([]Op, len(ops))
	for i, op := range ops {
		send[i] = op
		send[i].Params = make([]any, len(op.Params))
		for j, p := range op.Params {
			v, err := resolve(p, r.Vars)
			if err != nil {
				return err
			}
			send[i].Params[j] = v
		}
		if op.Args != nil {
			v, err := resolve(op.Args, r.Vars)
			if err != nil {
				return err
			}
			send[i].Args = v.(map[string]any)
		}
	}
	data, err := json.Marshal(send)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Hook, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("X-Hook-Token", r.HookToken)
	res, err := r.Client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if data, err = io.ReadAll(io.LimitReader(res.Body, maxAnswer)); err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("hook: %d %.400s", res.StatusCode, data)
	}
	v, err := redact.Decode(data)
	if err != nil {
		return err
	}
	for i, op := range ops {
		got, _ := lookup(v, fmt.Sprint(i))
		if op.Artisan != "" {
			if code, _ := lookup(got, "code"); textOf(code) != "0" {
				return fmt.Errorf("artisan %s: %v", op.Artisan, got)
			}
			continue
		}
		if op.Save == "" {
			continue
		}
		if row, ok := lookup(got, "0"); ok {
			m, _ := row.(map[string]any)
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			if len(keys) != 1 {
				return fmt.Errorf("select for %s must return one column, got %v", op.Save, slices.Sorted(slices.Values(keys)))
			}
			got = m[keys[0]]
		}
		r.Vars[op.Save] = got
	}
	return nil
}

// StartNode writes the configuration the panel gives out for a node; the
// container of the node starts Wings with it. JSON is valid YAML.
func (r *Runner) StartNode(ctx context.Context, id string, probe string) error {
	path, err := expand("application/nodes/{"+id+"}/configuration", r.Vars)
	if err != nil {
		return err
	}
	a, err := r.send(ctx, &Step{Method: http.MethodGet, Key: "app", Path: path}, path, nil)
	if err != nil {
		return err
	}
	cfg, ok := a.body.(map[string]any)
	if !ok || a.status != http.StatusOK {
		return fmt.Errorf("node configuration: status %d", a.status)
	}
	if err := patchNode(cfg); err != nil {
		return err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.NodeDir, "config.yml"), data, 0o600); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
		if err != nil {
			return err
		}
		if res, err := r.Client.Do(req); err == nil {
			_ = res.Body.Close()
			return nil
		}
		if !backoff.Wait(ctx, time.Second) {
			return ctx.Err()
		}
	}
	return errors.New("the node did not start")
}

// targetHost is the name of the recorder in the network of the stack.
func targetHost(d Dialect) string { return "target." + d.String() + ".example.com" }

// serveTarget stands in for the node a server is transferred to: it holds
// the upload of the source open until the source gives up, and accepts every
// other request.
func (r *Runner) serveTarget(ctx context.Context) (stop func(), err error) {
	if r.Target == "" {
		return func() {}, nil
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", r.Target)
	if err != nil {
		return nil, fmt.Errorf("transfer target: %w", err)
	}
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(targetNode)}
	go func() { _ = srv.Serve(l) }()
	return func() { _ = srv.Close() }, nil
}

func targetNode(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost {
		// Reading ends with an error once the source closes the request.
		buf := make([]byte, 1024)
		for {
			if _, err := req.Body.Read(buf); err != nil || !backoff.Wait(req.Context(), 100*time.Millisecond) {
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// patchNode allows the mount directory of the data set.
func patchNode(cfg map[string]any) error {
	cfg["allowed_mounts"] = []any{"/srv/compat"}
	return nil
}
