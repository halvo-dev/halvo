package platform

import "testing"

// SPEC-0013 D4: the holder image tag is the daemon version, with
// characters a Docker tag cannot hold replaced.
func TestHolderRef(t *testing.T) {
	for in, want := range map[string]string{
		"dev":             "halvo/netns-holder:dev",
		"1.0.0":           "halvo/netns-holder:1.0.0",
		"1.0.0+git.abc/x": "halvo/netns-holder:1.0.0-git.abc-x",
		"":                "halvo/netns-holder:v",
		"-rc":             "halvo/netns-holder:v-rc",
	} {
		if got := HolderRef(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
