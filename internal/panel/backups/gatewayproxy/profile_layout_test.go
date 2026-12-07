package gatewayproxy

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/halvo/halvo/internal/shared/ids"
)

// SPEC-0006 D118 (TASK-0415): only the panel writes .halvo-profile/ on a
// gateway target. A node reaches a gateway only through Layout, which admits
// repository prefixes and nothing else, so no method and no spelling of a
// profile path passes.
// AC: SPEC-0006 AC-65
// Task: TASK-0415 NEG-02
func TestLayoutRefusesProfilePaths(t *testing.T) {
	name := "ins_01m834d12we2e8b2v8d8353hcz.20261202T100000Z.json"
	repo := ids.New(ids.BackupRepository)
	if _, ok := Layout(&http.Request{Method: http.MethodPut, URL: &url.URL{Path: "/" + repo + "/config"}}); !ok {
		t.Fatal("control: repository config refused")
	}
	for _, p := range []string{
		"/.halvo-profile/" + name,
		"/.halvo-profile/",
		"/.halvo-profile",
		"/" + repo + "/../.halvo-profile/" + name,
		"/" + repo + "/.halvo-profile/" + name,
		"/" + repo + "/data/../../.halvo-profile/" + name,
		"/./.halvo-profile/" + name,
		"//.halvo-profile/" + name,
	} {
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			if _, ok := Layout(&http.Request{Method: m, URL: &url.URL{Path: p}}); ok {
				t.Errorf("%s %s admitted", m, p)
			}
		}
	}
	for _, raw := range []string{"/%2Ehalvo-profile/" + name, "/" + repo + "%2F..%2F.halvo-profile%2F" + name} {
		u, err := url.Parse("https://gw.example" + raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := Layout(&http.Request{Method: http.MethodPut, URL: u}); ok {
			t.Errorf("PUT %s admitted", raw)
		}
	}
	if StorageLayout(repo, "../.halvo-profile/"+name) || StorageLayout(repo, ".halvo-profile/"+name) {
		t.Error("storage layout admits a profile path")
	}
}
