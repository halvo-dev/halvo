package replay_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/halvo/halvo/test/compat/record"
)

// serverSteps make a server of the owner with a subuser.
func serverSteps(permissions ...any) []call {
	order := object{"name": "Alpha", "user": "{owner_id}", "egg": "{egg_echo}", "docker_image": "ghcr.io/pterodactyl/yolks:alpine", "startup": "sh ./serve.sh",
		"limits": object{"memory": 256, "swap": 0, "io": 500, "cpu": 50, "disk": 1024}, "feature_limits": object{"databases": 1, "allocations": 1, "backups": 1},
		"environment": object{"GREETING": "hello", "BUILD_NUMBER": "7"}, "allocation": object{"default": "{alloc_a}"}}
	return []call{
		{Name: "a server", Request: "POST /api/application/servers", Body: order, Status: http.StatusCreated, Save: map[string]string{"alpha": "attributes.identifier"}},
		{Name: "its subuser", Key: "client_owner", Request: "POST /api/client/servers/{alpha}/users", Body: object{"email": "member@example.com", "permissions": permissions}, Status: http.StatusOK},
	}
}

// decided returns a panel with the nodes and accounts of the recording, and
// a function that sends it requests.
func decided(t *testing.T, d record.Dialect) (w *world, send func(...call)) {
	t.Helper()
	w = newWorld(t, d, t.TempDir())
	_ = w.runner.Run(t.Context(), append(record.Seed(d), setup(d)...))
	if t.Failed() {
		t.FailNow()
	}
	return w, func(calls ...call) {
		t.Helper()
		for _, c := range calls {
			if err := w.call(t.Context(), nil, c); err != nil {
				t.Fatalf("%s, %s: %v", c.Name, c.Request, err)
			}
		}
	}
}

func bothDialects(t *testing.T, test func(*testing.T, record.Dialect)) {
	t.Parallel()
	for _, d := range record.Dialects {
		t.Run(d.String(), func(t *testing.T) { test(t, d) })
	}
}

// A key of the application API may set the language of a user, and only to
// one that Halvo has.
//
// Task: TASK-0532 AC-01 (SPEC-0016 D34)
func TestLanguageOfAUser(t *testing.T) {
	bothDialects(t, func(t *testing.T, d record.Dialect) {
		_, send := decided(t, d)
		user := func(language string) object {
			return object{"email": "member@example.com", "username": "member", "first_name": "Member", "last_name": "Example", "language": language}
		}
		send(call{Name: "German", Request: "PATCH /api/application/users/{member_id}", Body: user("de"), Status: http.StatusOK, Expect: map[string]any{"attributes.language": "de"}},
			call{Name: "a language that Halvo does not have", Request: "PATCH /api/application/users/{member_id}", Body: user("tlh"), Status: http.StatusUnprocessableEntity,
				Expect: map[string]any{"errors.0.code": "ValidationException", "errors.0.meta.source_field": "language"}},
			call{Name: "the user", Request: "GET /api/application/users/{member_id}", Status: http.StatusOK, Expect: map[string]any{"attributes.language": "de"}},
			call{Name: "the account", Key: "client_sub", Request: "GET /api/client/account", Status: http.StatusOK, Expect: map[string]any{"attributes.language": "de"}})
	})
}

// A server that is ordered without the values of its variables gets the
// defaults of the egg. Pterodactyl refuses it, and Pelican leaves them empty.
//
// Task: TASK-0532 AC-01 (SPEC-0016 D32)
func TestServerWithoutVariables(t *testing.T) {
	bothDialects(t, func(t *testing.T, d record.Dialect) {
		_, send := decided(t, d)
		order := serverSteps()[0]
		order.Body.(object)["environment"] = object{}
		order.Expect = map[string]any{"attributes.container.environment.GREETING": "hello", "attributes.container.environment.BUILD_NUMBER": "7"}
		send(order)
	})
}

// The names of files are taken as they are, and an archive is extracted only
// with the permission to change the files that it replaces.
//
// Task: TASK-0532 AC-01 (SPEC-0016 D22; S-01, S-12)
func TestFilesKeepTheirNamesAndPermissions(t *testing.T) {
	bothDialects(t, func(t *testing.T, d record.Dialect) {
		w, send := decided(t, d)
		if w.filesURL == "" {
			t.Skip("needs the File API of a node, as on Linux or with -tags halvo_e2e")
		}
		send(serverSteps("file.read", "file.read-content", "file.create", "file.archive")...)
		w.files.mu.Lock()
		w.files.list["notes"], w.files.list["notes "] = file{content: "without", mode: "0644", changed: w.Clock.Now()}, file{content: "with", mode: "0644", changed: w.Clock.Now()}
		w.files.list["a.zip"] = file{content: "serve.sh", mode: "0644", changed: w.Clock.Now()}
		script := w.files.list["serve.sh"].content
		w.files.mu.Unlock()
		content := func(name string) string {
			w.files.mu.Lock()
			defer w.files.mu.Unlock()
			return w.files.list[name].content
		}
		const files = " /api/client/servers/{alpha}/files/"
		send(call{Name: "delete the name with a space", Key: "client_owner", Request: "POST" + files + "delete", Body: object{"root": "/", "files": []any{"notes "}}, Status: http.StatusNoContent})
		if content("notes") != "without" || content("notes ") != "" {
			t.Errorf("notes has %q and the name with a space %q", content("notes"), content("notes "))
		}
		extract := call{Name: "extract without file.update", Key: "client_sub", Request: "POST" + files + "decompress", Body: object{"root": "/", "file": "a.zip"}, Status: http.StatusForbidden,
			Expect: map[string]any{"errors.0.status": "403"}}
		send(extract)
		if content("serve.sh") != script {
			t.Errorf("a refused archive wrote %q", content("serve.sh"))
		}
		extract.Name, extract.Key, extract.Status, extract.Expect = "extract as the owner", "client_owner", http.StatusNoContent, nil
		send(extract)
		if content("serve.sh") != "extracted" {
			t.Errorf("the archive left %q", content("serve.sh"))
		}
	})
}

// The panel holds at most four large files of one user at the same time. The
// next one is told to come back, and a small one still goes through.
//
// Task: TASK-0532 AC-01 (S-07, S-09)
func TestLargeFilesWaitForAPlace(t *testing.T) {
	bothDialects(t, func(t *testing.T, d record.Dialect) {
		w, send := decided(t, d)
		if w.filesURL == "" {
			t.Skip("needs the File API of a node, as on Linux or with -tags halvo_e2e")
		}
		send(serverSteps("file.read")...)
		back, err := w.reachFiles()
		w.must(err)
		// A file that is on its way to the node has its place.
		arrived, rest := make(chan string, 4), make(chan struct{})
		hold := func(name string) {
			if strings.HasPrefix(name, "large") {
				arrived <- name
				<-rest
			}
		}
		w.files.hold.Store(&hold)
		write := func(name string, size int) string {
			r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, w.URL+fmt.Sprint(w.fill("/api/client/servers/{alpha}/files/write?file="+name)), strings.NewReader(strings.Repeat("a", size)))
			if err != nil {
				return err.Error()
			}
			r.Header.Set("Content-Type", "text/plain")
			r.Header.Set("Authorization", fmt.Sprintf("Bearer %v", w.runner.Vars["key_client_owner"]))
			res, err := w.direct.RoundTrip(r)
			if err != nil {
				return err.Error()
			}
			text, err := io.ReadAll(res.Body)
			if err = errors.Join(err, res.Body.Close()); err != nil {
				return err.Error()
			}
			return fmt.Sprintf("%d %t %s", res.StatusCode, res.Header.Get("Retry-After") != "", text)
		}
		done := make(chan string, 4)
		for i := range 4 {
			go func() { done <- write(fmt.Sprint("large", i), 200<<10) }()
			select {
			case <-arrived:
			case answer := <-done:
				t.Fatalf("large file %d: %s", i, answer)
			}
		}
		if got := write("fifth", 200<<10); !strings.HasPrefix(got, "429 true ") || !strings.Contains(got, "ThrottleRequestsException") && !strings.Contains(got, "TooManyRequestsHttpException") {
			t.Errorf("the fifth: %s", got)
		}
		if got := write("small", 100); got != "204 false " {
			t.Errorf("a small file: %s", got)
		}
		close(rest)
		for range 4 {
			if got := <-done; got != "204 false " {
				t.Errorf("a large file: %s", got)
			}
		}
		if got := write("fifth", 200<<10); got != "204 false " {
			t.Errorf("the fifth, later: %s", got)
		}
		w.must(back())
	})
}
