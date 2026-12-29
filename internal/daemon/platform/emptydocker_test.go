package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// emptyDocker is a Docker without containers and networks.
func emptyDocker(t *testing.T, root string) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.52")
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/_ping"):
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"CgroupVersion": "2", "DockerRootDir": root, "ServerVersion": "29.4.3", "SecurityOptions": []string{"name=seccomp,profile=builtin"}})
		case strings.HasSuffix(path, "/version"):
			_ = json.NewEncoder(w).Encode(map[string]any{"Version": "29.4.3", "ApiVersion": "1.52", "MinAPIVersion": "1.44"})
		case strings.HasSuffix(path, "/containers/json"), strings.HasSuffix(path, "/images/json"), strings.HasSuffix(path, "/networks"):
			_, _ = w.Write([]byte("[]"))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not here"}`))
		}
	}))
	t.Cleanup(s.Close)
	return s
}
