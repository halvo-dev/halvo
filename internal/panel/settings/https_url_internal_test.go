package settings

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/secret"
)

// The address of an integration is empty or an https URL with a host, in the
// environment as in a request: no other scheme, no user info, no fragment.
//
// Task: TASK-0543 AC-01
func TestTASK0543HTTPSURLSettings(t *testing.T) {
	for _, key := range []gensettings.Key{gensettings.IntegrationsPasteUrl, gensettings.IntegrationsTelemetryUrl} {
		d, _ := gensettings.Describe(key)
		if d.Format != FormatHTTPSURL || d.Default != "" || d.MaxLen != 2048 {
			t.Errorf("%s = %+v, want an https_url that is empty by default", key, d)
		}
		for _, good := range []string{
			"", "https://paste.example.com", "https://paste.example.com/", "https://paste.example.com:8443/api/new?raw=1",
			"https://192.0.2.7/x", "https://[2001:db8::7]:443/x", "https://paste.example.com?a=b",
			"https://paste.example.com/" + strings.Repeat("a", 2048-len("https://paste.example.com/")),
		} {
			if v, err := parseEnv(d, good); good != "" && (err != nil || v != good) || !valid(d, good) {
				t.Errorf("%s: %q refused: %v", key, good, err)
			}
		}
		for _, bad := range []string{
			"http://paste.example.com", "HTTPS://paste.example.com", "file:///etc/passwd", "paste.example.com", "//paste.example.com", "https:paste",
			"https://", "https:///path", "https://:443/", "https://paste.example.com:", "https://paste.example.com:0", "https://paste.example.com:65536", "https://paste.example.com:x",
			"https://user@paste.example.com", "https://user:secret@paste.example.com/", "https://paste.example.com/#part", "https://paste.example.com#",
			"https://paste.example.com\\@evil.example", "https://paste example.com", "https://paste.example.com/a b", " https://paste.example.com",
			"https://paste.example.com/\x7f", "https://paste.example.com/%zz", "https://paste.example.com/\n",
			"https://paste.example.com/" + strings.Repeat("a", 2049-len("https://paste.example.com/")),
		} {
			if v, err := parseEnv(d, bad); err == nil || valid(d, bad) {
				t.Errorf("%s: %q accepted as %v", key, bad, v)
			}
		}
	}
}

// The panel does not start with a wrong address in the environment. The error
// names the variable and says what is expected, but not the value.
//
// Task: TASK-0543 AC-01
func TestTASK0543WrongAddressInTheEnvironment(t *testing.T) {
	for _, name := range []string{"HALVO_INTEGRATIONS_PASTE_URL", "HALVO_INTEGRATIONS_TELEMETRY_URL"} {
		for _, bad := range []string{"http://paste.example.com/planted", "https://planted:planted@paste.example.com", "https://paste.example.com/#planted", "planted", "https://paste.example.com/" + strings.Repeat("planted", 300)} {
			_, err := New(new(pgxpool.Pool), nil, secret.Secret{}, func(k string) string {
				if k == name {
					return bad
				}
				return ""
			}, nil)
			if err == nil {
				t.Fatalf("%s accepted %q", name, bad)
			}
			for _, want := range []string{name, "https://", "user info", "fragment", "2048"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not say %q: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "planted") || strings.Contains(err.Error(), "example") {
				t.Errorf("the error holds the value: %v", err)
			}
		}
	}
}

// The API publishes the pattern that the panel checks.
//
// Task: TASK-0543 AC-01
func TestTASK0543HTTPSURLPatternIsTheContracts(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/openapi/panel.yaml")
	if err != nil {
		t.Fatal(err)
	}
	core := strings.TrimSuffix(strings.TrimPrefix(httpsURL.String(), "^"), "$")
	if want := `"pattern": ` + strconv.Quote("^("+core+")?$"); strings.Count(string(raw), want) != 2 {
		t.Errorf("the contract lacks %s for both addresses", want)
	}
}
