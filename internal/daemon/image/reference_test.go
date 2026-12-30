package image

import (
	"slices"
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

// Every node trusts these publishers unless its operator says otherwise, so a
// new default has to be added here as well.
//
// Task: TASK-0556 AC-02
func TestDefaultPrefixes(t *testing.T) {
	want := []string{
		"docker.io/library/eclipse-temurin:",
		"ghcr.io/parkervcp/games:", "ghcr.io/parkervcp/installers:", "ghcr.io/parkervcp/steamcmd:", "ghcr.io/parkervcp/yolks:",
		"ghcr.io/pelican-eggs/games:", "ghcr.io/pelican-eggs/installers:", "ghcr.io/pelican-eggs/steamcmd:", "ghcr.io/pelican-eggs/yolks:",
		"ghcr.io/ptero-eggs/installers:", "ghcr.io/ptero-eggs/yolks:",
		"ghcr.io/pterodactyl/games:", "ghcr.io/pterodactyl/installers:", "ghcr.io/pterodactyl/steamcmd:", "ghcr.io/pterodactyl/yolks:",
	}
	if got := slices.Sorted(slices.Values(DefaultPrefixes())); !slices.Equal(got, want) {
		t.Errorf("default prefixes %q, want %q", got, want)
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
		"ghcr.io/ptero-eggs/yolks:java_21":             Pullable,
		"ghcr.io/ptero-eggs/installers:debian":         Pullable,
		"ghcr.io/ptero-eggs/games:arma3":               NotAllowed, // no egg uses it any more
		"ghcr.io/pterodactyl/games:rust":               Pullable,   // Task: TASK-0556 AC-02
		"ghcr.io/pterodactyl/steamcmd:debian":          Pullable,
		"ghcr.io/parkervcp/games:source":               Pullable,
		"ghcr.io/parkervcp/steamcmd:debian":            Pullable,
		"ghcr.io/pelican-eggs/games:source":            Pullable,
		"ghcr.io/pelican-eggs/steamcmd:debian":         Pullable,
		"ghcr.io/pelican-eggs/apps:uptimekuma":         NotAllowed,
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

// An unqualified name is a name on Docker Hub, as Docker reads it. The trusted
// set decides on the full name, whichever way the egg or the operator wrote it.
// By default eclipse-temurin is the only allowed image on Docker Hub.
//
// Task: TASK-0556 AC-02, TASK-0735 AC-01
func TestDecideOnTheResolvedName(t *testing.T) {
	for name, tc := range map[string]struct {
		exact, prefixes []string
		ref, resolved   string
		want            Decision
	}{
		"official image, default":  {nil, DefaultPrefixes(), "redis:7", "docker.io/library/redis:7", NotAllowed},
		"user image, default":      {nil, DefaultPrefixes(), "itzg/minecraft-server:latest", "docker.io/itzg/minecraft-server:latest", NotAllowed},
		"looks like a prefix":      {nil, DefaultPrefixes(), "pterodactyl/yolks:java_21", "docker.io/pterodactyl/yolks:java_21", NotAllowed},
		"Java, default":            {nil, DefaultPrefixes(), "eclipse-temurin:8-jdk", "docker.io/library/eclipse-temurin:8-jdk", Pullable},
		"Java, long":               {nil, DefaultPrefixes(), "docker.io/library/eclipse-temurin:21-jre", "docker.io/library/eclipse-temurin:21-jre", Pullable},
		"Java, no namespace":       {nil, DefaultPrefixes(), "docker.io/eclipse-temurin:21-jre", "docker.io/library/eclipse-temurin:21-jre", Pullable},
		"Java, old name of Hub":    {nil, DefaultPrefixes(), "index.docker.io/library/eclipse-temurin:21-jre", "docker.io/library/eclipse-temurin:21-jre", Pullable},
		"Java, digest":             {nil, DefaultPrefixes(), "eclipse-temurin@" + digest, "docker.io/library/eclipse-temurin@" + digest, Pullable},
		"Java, longer name":        {nil, DefaultPrefixes(), "eclipse-temurin-evil:1", "docker.io/library/eclipse-temurin-evil:1", NotAllowed},
		"Java, other owner":        {nil, DefaultPrefixes(), "someone/eclipse-temurin:1", "docker.io/someone/eclipse-temurin:1", NotAllowed},
		"Java as an owner":         {nil, DefaultPrefixes(), "eclipse-temurin/evil:1", "docker.io/eclipse-temurin/evil:1", NotAllowed},
		"Java, below the image":    {nil, DefaultPrefixes(), "docker.io/library/eclipse-temurin/evil:1", "docker.io/library/eclipse-temurin/evil:1", NotAllowed},
		"Java, other registry":     {nil, DefaultPrefixes(), "ghcr.io/library/eclipse-temurin:1", "ghcr.io/library/eclipse-temurin:1", NotAllowed},
		"Java, own list":           {nil, []string{"ghcr.io/ptero-eggs/yolks:"}, "eclipse-temurin:8-jdk", "docker.io/library/eclipse-temurin:8-jdk", NotAllowed},
		"official image":           {nil, []string{"docker.io/library/"}, "redis:7", "docker.io/library/redis:7", Pullable},
		"official image, long":     {nil, []string{"docker.io/library/"}, "docker.io/redis:7", "docker.io/library/redis:7", Pullable},
		"not an official image":    {nil, []string{"docker.io/library/"}, "library2/redis:7", "docker.io/library2/redis:7", NotAllowed},
		"user image":               {nil, []string{"docker.io/itzg/minecraft-server:"}, "itzg/minecraft-server:latest", "docker.io/itzg/minecraft-server:latest", Pullable},
		"old name of Docker Hub":   {nil, []string{"index.docker.io/itzg/"}, "itzg/minecraft-server:latest", "docker.io/itzg/minecraft-server:latest", Pullable},
		"exact image, short":       {[]string{"redis:7"}, nil, "docker.io/library/redis:7", "docker.io/library/redis:7", LocalOnly},
		"exact image, other image": {[]string{"redis:7"}, nil, "someone/redis:7", "docker.io/someone/redis:7", NotAllowed},
	} {
		set, err := NewSet(tc.exact, tc.prefixes)
		if err != nil {
			t.Fatal(name, err)
		}
		if ref, got := set.Decide(tc.ref); got != tc.want || ref.String() != tc.resolved {
			t.Errorf("%s: Decide(%q) = %q, %d; want %q, %d", name, tc.ref, ref.String(), got, tc.resolved, tc.want)
		}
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
