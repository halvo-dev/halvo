package ids

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var idPattern = regexp.MustCompile(`^(usr|node|srv|cmd|key|egg|eim|fop|alloc|sub|bkp|bkt|brp|rst|bdl|bcm|bat|rot|bls|sch|tsk|run|dbh|db|dbo|whk|whd|pk|idp|ido|sshk|ses|tkt|wac|rol|trf|tfb|mnt|upd|eis|ntf|bnr|dls)_[0-9a-z]{26}$`)

func TestNewFormatAndRoundTrip(t *testing.T) {
	for _, p := range Prefixes() {
		id := New(p)
		if !idPattern.MatchString(id) || !strings.HasPrefix(id, string(p)+"_") {
			t.Fatalf("New(%s) = %q does not match the contract pattern", p, id)
		}
		u, err := Parse(p, id)
		if err != nil {
			t.Fatalf("Parse(%s, %q): %v", p, id, err)
		}
		if got := string(p) + "_" + encode(u); got != id {
			t.Fatalf("round trip %q -> %q", id, got)
		}
		if u[6]>>4 != 7 || u[8]>>6 != 2 {
			t.Fatalf("%q is not a UUIDv7: % x", id, u)
		}
	}
}

func TestTimestamp(t *testing.T) {
	at := time.Date(2026, 11, 23, 12, 0, 0, 123_000_000, time.UTC)
	g := NewGenerator(func() time.Time { return at })
	u, err := Parse(Server, g.New(Server))
	if err != nil {
		t.Fatal(err)
	}
	if !u.Time().Equal(at) {
		t.Fatalf("Time() = %v, want %v", u.Time(), at)
	}
}

func TestOrdering(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	g := NewGenerator(clock)

	var got []string
	for i := 0; i < 10_000; i++ { // > 4096: forces counter overflow within one ms
		got = append(got, g.New(Command))
		if i%3000 == 0 {
			mu.Lock()
			now = now.Add(-time.Second) // clock jumps backwards
			mu.Unlock()
		}
		if i%3333 == 0 {
			mu.Lock()
			now = now.Add(time.Hour)
			mu.Unlock()
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Fatalf("IDs not strictly increasing at %d: %q >= %q", i, got[i-1], got[i])
		}
	}

	// Lexicographic order equals UUID byte order equals creation order.
	shuffled := append([]string(nil), got...)
	sort.Sort(sort.Reverse(sort.StringSlice(shuffled)))
	sort.Strings(shuffled)
	for i := range got {
		if shuffled[i] != got[i] {
			t.Fatalf("sort order differs from creation order at %d", i)
		}
	}
}

func TestConcurrentUnique(t *testing.T) {
	g := NewGenerator(nil)
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 2000 {
				id := g.New(User)
				mu.Lock()
				if seen[id] {
					t.Errorf("duplicate %s", id)
				}
				seen[id] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

func TestParseRejects(t *testing.T) {
	valid := New(Server)
	suffix := strings.TrimPrefix(valid, "srv_")
	nonV7 := "srv_" + encode(UUID{6: 0x40, 8: 0x80})      // version 4
	badVariant := "srv_" + encode(UUID{6: 0x70, 8: 0x40}) // NCS variant
	cases := map[string]string{
		"empty":             "",
		"wrong prefix":      "usr_" + suffix,
		"prefix only":       "srv_",
		"no underscore":     "srv" + suffix,
		"uppercase prefix":  "SRV_" + suffix,
		"uppercase":         "srv_" + strings.ToUpper(suffix),
		"too short":         valid[:len(valid)-1],
		"too long":          valid + "0",
		"trailing space":    valid + " ",
		"excluded letter i": "srv_" + suffix[:25] + "i",
		"excluded letter l": "srv_" + suffix[:25] + "l",
		"excluded letter o": "srv_" + suffix[:25] + "o",
		"excluded letter u": "srv_" + suffix[:25] + "u",
		"overflow":          "srv_8" + suffix[1:],
		"max overflow":      "srv_" + strings.Repeat("z", 26),
		"not v7":            nonV7,
		"bad variant":       badVariant,
		"non-ascii":         "srv_" + suffix[:24] + "é",
		"double prefix":     "srv_srv_" + suffix[:22],
	}
	for name, s := range cases {
		if _, err := Parse(Server, s); err == nil {
			t.Errorf("%s: Parse(srv, %q) accepted", name, s)
		}
		if Valid(Server, s) {
			t.Errorf("%s: Valid(srv, %q) = true", name, s)
		}
	}
	if _, err := Parse(Prefix("evil"), "evil_"+suffix); err == nil {
		t.Error("unknown prefix accepted")
	}
	for _, p := range []Prefix{User, Node, Command, Key} {
		if Valid(p, valid) {
			t.Errorf("Valid(%s, %q) = true for a srv ID", p, valid)
		}
	}
}

func TestNewUnknownPrefixPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New with an unknown prefix did not panic")
		}
	}()
	New(Prefix("bogus"))
}

func FuzzParse(f *testing.F) {
	f.Add("srv_" + strings.TrimPrefix(New(Server), "srv_"))
	f.Add("srv_zzzzzzzzzzzzzzzzzzzzzzzzzz")
	f.Fuzz(func(t *testing.T, s string) {
		u, err := Parse(Server, s)
		if err != nil {
			return
		}
		if got := "srv_" + encode(u); got != s {
			t.Fatalf("accepted %q but re-encodes to %q", s, got)
		}
	})
}

// SPEC-0002 § Contract delta: EggID ^egg_[0-9a-z]{26}$ and EggImportID
// ^eim_[0-9a-z]{26}$ (additive; the M1 prefixes are unchanged).
func TestEggPrefixes(t *testing.T) {
	pattern := map[Prefix]*regexp.Regexp{
		Egg:       regexp.MustCompile(`^egg_[0-9a-z]{26}$`),
		EggImport: regexp.MustCompile(`^eim_[0-9a-z]{26}$`),
	}
	for p, re := range pattern {
		id := New(p)
		if !re.MatchString(id) || !Valid(p, id) {
			t.Errorf("%s: %q", p, id)
		}
		for _, other := range []Prefix{User, Node, Server, Command, Key} {
			if Valid(other, id) {
				t.Errorf("%q valid as %s", id, other)
			}
		}
	}
	if Valid(Egg, New(EggImport)) || Valid(EggImport, New(Egg)) {
		t.Error("egg and egg import IDs are interchangeable")
	}
}

// SPEC-0003 § Contract delta: FileOperationID ^fop_[0-9a-z]{26}$ (additive).
func TestFileOperationPrefix(t *testing.T) {
	re := regexp.MustCompile(`^fop_[0-9a-z]{26}$`)
	id := New(FileOperation)
	if !re.MatchString(id) || !Valid(FileOperation, id) {
		t.Fatalf("%q", id)
	}
	for _, other := range []Prefix{User, Node, Server, Command, Key, Egg, EggImport} {
		if Valid(other, id) || Valid(FileOperation, New(other)) {
			t.Errorf("fop and %s IDs are interchangeable", other)
		}
	}
}

// SPEC-0005 § Contract delta: AllocationID ^alloc_[0-9a-z]{26}$ and
// SubuserID ^sub_[0-9a-z]{26}$ (additive), with a Parse round trip.
func TestAllocAndSubuserPrefixes(t *testing.T) {
	pattern := map[Prefix]*regexp.Regexp{
		Alloc:   regexp.MustCompile(`^alloc_[0-9a-z]{26}$`),
		Subuser: regexp.MustCompile(`^sub_[0-9a-z]{26}$`),
	}
	for p, re := range pattern {
		if !slices.Contains(Prefixes(), p) {
			t.Fatalf("%s is not in Prefixes()", p)
		}
		id := New(p)
		if !re.MatchString(id) || !Valid(p, id) {
			t.Fatalf("%s: %q", p, id)
		}
		u, err := Parse(p, id)
		if err != nil || string(p)+"_"+encode(u) != id {
			t.Fatalf("%s: round trip of %q: %v", p, id, err)
		}
		for _, other := range []Prefix{User, Node, Server, Command, Key, Egg, EggImport, FileOperation} {
			if Valid(other, id) || Valid(p, New(other)) {
				t.Errorf("%s and %s IDs are interchangeable", p, other)
			}
		}
	}
	if Valid(Alloc, New(Subuser)) || Valid(Subuser, New(Alloc)) {
		t.Error("allocation and subuser IDs are interchangeable")
	}
	// A user ID is never accepted where a membership ID is expected (D52).
	if Valid(Subuser, New(User)) {
		t.Error("a user ID parses as a subuser ID")
	}
}

// Task: TASK-0452 AC-01
func TestBackupPrefixes(t *testing.T) {
	prefixes := []Prefix{Backup, BackupTarget, BackupRepository, Restore, BackupDownload, BackupComparison, BackupAttempt, RecoveryRotation, RepositoryLease}
	want := []string{"bkp", "bkt", "brp", "rst", "bdl", "bcm", "bat", "rot", "bls"}
	for i, p := range prefixes {
		if string(p) != want[i] {
			t.Fatalf("prefix %d = %q", i, p)
		}
		id := New(p)
		u, err := Parse(p, id)
		if err != nil || string(p)+"_"+encode(u) != id {
			t.Fatalf("%s round trip: %v", id, err)
		}
	}
}

func TestScheduleDatabasePrefixes(t *testing.T) {
	prefixes := []Prefix{Schedule, Task, ScheduleRun, DatabaseHost, Database, DatabaseOperation}
	want := []string{"sch", "tsk", "run", "dbh", "db", "dbo"}
	for i, p := range prefixes {
		if string(p) != want[i] || !slices.Contains(Prefixes(), p) {
			t.Fatalf("prefix %d = %q", i, p)
		}
		value := New(p)
		u, err := Parse(p, value)
		if err != nil || string(p)+"_"+encode(u) != value {
			t.Fatalf("%s round trip: %v", value, err)
		}
		for _, other := range Prefixes() {
			if other != p && Valid(other, value) {
				t.Errorf("%s accepted as %s", p, other)
			}
		}
	}
}

func TestWebhookPrefixes(t *testing.T) {
	for _, p := range []Prefix{Webhook, WebhookDelivery} {
		id := New(p)
		if !Valid(p, id) {
			t.Fatalf("invalid %s ID: %s", p, id)
		}
		if Valid(Server, id) {
			t.Fatal("cross-type ID accepted")
		}
	}
}

// SPEC-0009 (TASK-0080): the auth and account prefixes; API keys keep key_
// (D85) and sessions get the public ses_ ID.
func TestAuthAccountPrefixes(t *testing.T) {
	want := map[Prefix]string{Passkey: "pk", IdentityProvider: "idp", Identity: "ido", SSHKey: "sshk", Session: "ses", Ticket: "tkt", WebAuthnChallenge: "wac", Key: "key"}
	for p, s := range want {
		if string(p) != s {
			t.Fatalf("prefix %q, want %q", p, s)
		}
		id := New(p)
		if !Valid(p, id) || !strings.HasPrefix(id, s+"_") {
			t.Fatalf("invalid %s ID: %s", p, id)
		}
		for other := range want {
			if other != p && Valid(other, id) {
				t.Fatalf("%s ID %s accepted as %s", p, id, other)
			}
		}
	}
	if Valid(Session, "ses_"+strings.Repeat("0", 25)) {
		t.Fatal("short session ID accepted")
	}
}

// SPEC-0010 D1 (TASK-0090): role IDs are rol_… and distinct from every
// other prefix, including the similar rot_ of recovery rotations.
func TestRolePrefix(t *testing.T) {
	if Role != "rol" {
		t.Fatalf("prefix %q", Role)
	}
	id := New(Role)
	if !Valid(Role, id) || !strings.HasPrefix(id, "rol_") {
		t.Fatalf("invalid role ID %s", id)
	}
	for _, other := range Prefixes() {
		if other != Role && Valid(other, id) {
			t.Fatalf("role ID %s accepted as %s", id, other)
		}
	}
	if !slices.Contains(Prefixes(), Role) {
		t.Fatal("Role is not a known prefix")
	}
}

// SPEC-0011 (TASK-0103): transfers are trf_…, transfer batches tfb_… and
// mounts mnt_…; each is a known prefix and distinct from every other.
func TestSPEC0011Prefixes(t *testing.T) {
	for prefix, want := range map[Prefix]string{Transfer: "trf", TransferBatch: "tfb", Mount: "mnt"} {
		if string(prefix) != want || !slices.Contains(Prefixes(), prefix) {
			t.Fatalf("prefix %q, want a known %q", prefix, want)
		}
		id := New(prefix)
		if !Valid(prefix, id) || !strings.HasPrefix(id, want+"_") {
			t.Fatalf("invalid ID %s", id)
		}
		for _, other := range Prefixes() {
			if other != prefix && Valid(other, id) {
				t.Fatalf("ID %s accepted as %s", id, other)
			}
		}
	}
}

// SPEC-0012 (TASK-0111, D45(5)): update runs are upd_… (not run_…, which is
// ScheduleRun) and egg index sources eis_…; each is a known prefix and
// distinct from every other.
func TestSPEC0012Prefixes(t *testing.T) {
	for prefix, want := range map[Prefix]string{UpdateRun: "upd", EggIndexSource: "eis"} {
		if string(prefix) != want || !slices.Contains(Prefixes(), prefix) {
			t.Fatalf("prefix %q, want a known %q", prefix, want)
		}
		id := New(prefix)
		if !Valid(prefix, id) || !strings.HasPrefix(id, want+"_") {
			t.Fatalf("invalid ID %s", id)
		}
		for _, other := range Prefixes() {
			if other != prefix && Valid(other, id) {
				t.Fatalf("ID %s accepted as %s", id, other)
			}
		}
	}
	if Valid(ScheduleRun, New(UpdateRun)) || Valid(UpdateRun, New(ScheduleRun)) {
		t.Fatal("update runs and schedule runs share a prefix")
	}
}

// SPEC-0013 (TASK-0120, D13, D14): notifications are ntf_… and admin banners
// bnr_…; each is a known prefix and distinct from every other.
func TestSPEC0013Prefixes(t *testing.T) {
	for prefix, want := range map[Prefix]string{Notification: "ntf", Banner: "bnr"} {
		if string(prefix) != want || !slices.Contains(Prefixes(), prefix) {
			t.Fatalf("prefix %q, want a known %q", prefix, want)
		}
		id := New(prefix)
		if !Valid(prefix, id) || !strings.HasPrefix(id, want+"_") {
			t.Fatalf("invalid ID %s", id)
		}
		for _, other := range Prefixes() {
			if other != prefix && Valid(other, id) {
				t.Fatalf("ID %s accepted as %s", id, other)
			}
		}
	}
}

// SPEC-0014 (TASK-0128, D34): daemon download sessions are dls_…, a known
// prefix distinct from every other (the contract's DownloadSessionID).
func TestSPEC0014DownloadSessionPrefix(t *testing.T) {
	if string(DownloadSession) != "dls" || !slices.Contains(Prefixes(), DownloadSession) {
		t.Fatalf("prefix %q", DownloadSession)
	}
	id := New(DownloadSession)
	if !Valid(DownloadSession, id) || !regexp.MustCompile(`^dls_[0-9a-z]{26}$`).MatchString(id) {
		t.Fatalf("invalid ID %s", id)
	}
	for _, other := range Prefixes() {
		if other != DownloadSession && Valid(other, id) {
			t.Fatalf("ID %s accepted as %s", id, other)
		}
	}
}
