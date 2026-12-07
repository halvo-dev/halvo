package image

import (
	"strings"
	"testing"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// AC-27, D46: grammar and normalization.
// AC: SPEC-0002 AC-27
func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"ubuntu:24.04":                      "docker.io/library/ubuntu:24.04",
		"halvo/test-server:m1":              "docker.io/halvo/test-server:m1",
		"docker.io/library/alpine:3":        "docker.io/library/alpine:3",
		"index.docker.io/alpine:3":          "docker.io/library/alpine:3",
		"GHCR.IO/pterodactyl/yolks:java_21": "ghcr.io/pterodactyl/yolks:java_21",
		"ghcr.io:443/pterodactyl/yolks:x":   "ghcr.io/pterodactyl/yolks:x",
		"localhost:5000/a/b:c":              "localhost:5000/a/b:c",
		"localhost/a:c":                     "localhost/a:c",
		"ghcr.io/a/b@" + digest:             "ghcr.io/a/b@" + digest,
		"ghcr.io/a/b:t@" + digest:           "ghcr.io/a/b:t@" + digest,
		"a__b/c-d.e:T_1.x-y":                "docker.io/a__b/c-d.e:T_1.x-y",
	} {
		r, err := Parse(in)
		if err != nil || r.String() != want {
			t.Errorf("Parse(%q) = %q, %v; want %q", in, r.String(), err, want)
		}
	}
	for _, in := range []string{"", "ubuntu", "ghcr.io/a/b", "Ubuntu:1", "a b:1", "a:1 ", "ghcr.io/a/b@sha256:short", "ghcr.io/a/b@md5:" + strings.Repeat("0", 64), "a/-b:1", "a/b_:1", "a/b:-x", "a/b:" + strings.Repeat("x", 129), "a//b:1", "/a:1", "a/b:1@", "ghcr.io/a/../b:1", "a\x00:1", "@" + digest, "ex ample.com/a:1", "a/b:c:d"} {
		if r, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) accepted as %q", in, r.String())
		}
	}
}

// AC-27, D46: prefix matching on ':' and '/' boundaries; digests by
// repository; exact images local-only.
// AC: SPEC-0002 AC-27
func TestDecide(t *testing.T) {
	set, err := NewSet([]string{"halvo/test-server:m1", "halvo/test-installer:m2"}, append(DefaultPrefixes(), "registry.example.com:5000/eggs/"))
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[string]Decision{
		"halvo/test-server:m1":                         LocalOnly,
		"docker.io/halvo/test-server:m1":               LocalOnly,
		"halvo/test-server:m2":                         NotAllowed,
		"ghcr.io/pterodactyl/yolks:java_21":            Pullable,
		"GHCR.io/pterodactyl/yolks:java_21":            Pullable,
		"ghcr.io/pterodactyl/yolks@" + digest:          Pullable,
		"ghcr.io/pterodactyl/yolks:java_21@" + digest:  Pullable,
		"ghcr.io/pterodactyl/yolks-evil:x":             NotAllowed,
		"ghcr.io/pterodactyl/yolks/sub:x":              NotAllowed,
		"ghcr.io/pterodactyl/installers:alpine":        Pullable,
		"ghcr.io/pterodactylx/yolks:x":                 NotAllowed,
		"ghcr.io/parkervcp/yolks:debian":               Pullable,
		"ghcr.io/pelican-eggs/yolks:java_21":           Pullable,
		"registry.example.com:5000/eggs/a:1":           Pullable,
		"registry.example.com:5000/eggs/a/b:1":         Pullable,
		"registry.example.com:5000/eggsx/a:1":          NotAllowed,
		"registry.example.com/eggs/a:1":                NotAllowed,
		"ghcr.io/pterodactyl/yolks":                    NotAllowed, // no tag, no digest
		"evil.example.com/ghcr.io/pterodactyl/yolks:x": NotAllowed,
		"ghcr.io.evil.example.com/pterodactyl/yolks:x": NotAllowed,
		"attacker/image:latest":                        NotAllowed,
	} {
		if _, got := set.Decide(ref); got != want {
			t.Errorf("Decide(%q) = %d, want %d", ref, got, want)
		}
	}
	for _, bad := range []string{"ghcr.io/pterodactyl/yolks", "pterodactyl/yolks:", "ghcr.io/:", "ghcr.io/A/:", ":"} {
		if _, err := NewSet(nil, []string{bad}); err == nil {
			t.Errorf("prefix %q accepted", bad)
		}
	}
	if _, err := NewSet([]string{"no-tag"}, nil); err == nil {
		t.Error("exact image without tag accepted")
	}
}

// SPEC-0013 D4 (TASK-0121 review F9): the netns holder's repository is
// never a configured, local-only or pulled image, on any registry.
func TestHolderRepositoryReserved(t *testing.T) {
	set, err := NewSet([]string{"halvo/netns-holder:dev", "halvo/test-server:m1"}, []string{"docker.io/halvo/", "ghcr.io/halvo/"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"halvo/netns-holder:dev", "docker.io/halvo/netns-holder:1.0.0", "ghcr.io/halvo/netns-holder:1.0.0"} {
		if set.Allowed(ref) {
			t.Errorf("%s allowed", ref)
		}
	}
	if !set.Allowed("halvo/test-server:m1") || !set.Allowed("docker.io/halvo/other:1") {
		t.Fatal("other images refused")
	}
}
