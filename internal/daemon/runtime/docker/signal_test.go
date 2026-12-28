package docker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/runtime"
)

// Signal sends the signal of the contract. Without one it is the native stop:
// the signal that Docker's own stop would send, and nothing that waits or kills.
//
// Task: TASK-0556 AC-01
func TestSignal(t *testing.T) {
	const kill, inspect = "POST /containers/c1/kill?signal=", "GET /containers/c1/json"
	for name, tc := range map[string]struct {
		signal daemonv1.StopSignal
		config string // of the container
		want   []string
		code   string
	}{
		"SIGTERM":                {daemonv1.StopSignal_STOP_SIGNAL_SIGTERM, "", []string{kill + "SIGTERM"}, ""},
		"SIGINT":                 {daemonv1.StopSignal_STOP_SIGNAL_SIGINT, "", []string{kill + "SIGINT"}, ""},
		"SIGABRT":                {daemonv1.StopSignal_STOP_SIGNAL_SIGABRT, "", []string{kill + "SIGABRT"}, ""},
		"SIGKILL":                {daemonv1.StopSignal_STOP_SIGNAL_SIGKILL, "", []string{kill + "SIGKILL"}, ""},
		"native":                 {0, `{"StopSignal":"SIGQUIT"}`, []string{inspect, kill + "SIGQUIT"}, ""},
		"native, image without":  {0, `{}`, []string{inspect, kill + "SIGTERM"}, ""},
		"native, without config": {0, `null`, []string{inspect, kill + "SIGTERM"}, ""},
		"native, no container":   {0, "", []string{inspect}, "runtime_failed"},
		"unknown":                {99, "", nil, "validation_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path := strings.TrimPrefix(req.URL.Path, "/v1.56")
				switch {
				case strings.HasSuffix(path, "/_ping"):
					w.Header().Set("API-Version", "1.56")
					return
				case path == "/info":
					_, _ = fmt.Fprint(w, `{"CgroupVersion":"2"}`)
					return
				}
				call := req.Method + " " + path
				if req.URL.RawQuery != "" {
					call += "?" + req.URL.RawQuery
				}
				got = append(got, call)
				switch {
				case strings.HasSuffix(path, "/kill"):
					w.WriteHeader(http.StatusNoContent)
				case tc.config != "":
					_, _ = fmt.Fprintf(w, `{"Id":"c1","Config":%s}`, tc.config)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"no such container"}`)
				}
			}))
			defer engine.Close()
			t.Setenv("DOCKER_HOST", engine.URL)
			t.Setenv("DOCKER_API_VERSION", "1.56")
			r, err := New(t.Context(), Config{UID: 988, GID: 988, Policy: testPolicy("halvo/test-server:m1"), LogMaxSize: "10m", LogMaxFile: 3})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close() }()
			got = nil
			err = r.Signal(t.Context(), "c1", tc.signal)
			if (err != nil) != (tc.code != "") || err != nil && runtime.Code(err) != tc.code || !slices.Equal(got, tc.want) {
				t.Fatalf("error %v, calls %q; want %q, %q", err, got, tc.code, tc.want)
			}
		})
	}
}
