package totp

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfcSecret is the SHA-1 seed of RFC 4226 Appendix D and RFC 6238
// Appendix B.
var rfcSecret = []byte("12345678901234567890")

// SPEC-0009 AC-02: the RFC 4226 HOTP vectors (6 digits).
// AC: SPEC-0009 AC-02
func TestHOTPVectors(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for i, w := range want {
		if got := HOTP(rfcSecret, uint64(i), 6); got != w {
			t.Errorf("HOTP(%d) = %s, want %s", i, got, w)
		}
	}
}

// SPEC-0009 AC-02: the RFC 6238 SHA-1 vectors (8 digits, T0 = 0, X = 30).
// AC: SPEC-0009 AC-02
func TestTOTPVectors(t *testing.T) {
	for _, v := range []struct {
		unix int64
		step uint64
		code string
	}{
		{59, 0x1, "94287082"},
		{1111111109, 0x23523EC, "07081804"},
		{1111111111, 0x23523ED, "14050471"},
		{1234567890, 0x273EF07, "89005924"},
		{2000000000, 0x3F940AA, "69279037"},
		{20000000000, 0x27BC86AA, "65353130"},
	} {
		at := time.Unix(v.unix, 0)
		if s := Step(at); s != v.step {
			t.Errorf("Step(%d) = %#x, want %#x", v.unix, s, v.step)
		}
		if got := HOTP(rfcSecret, Step(at), 8); got != v.code {
			t.Errorf("TOTP(%d) = %s, want %s", v.unix, got, v.code)
		}
	}
	if Step(time.Unix(-5, 0)) != 0 {
		t.Fatal("negative time")
	}
}

// SPEC-0009 AC-02, D2: ±1 step with an injected clock, replay refusal of
// every step ≤ the last accepted one, the format.
// AC: SPEC-0009 AC-02
func TestVerifyWindowAndReplay(t *testing.T) {
	secret := NewSecret()
	now := time.Unix(1_800_000_015, 0)
	cur := Step(now)
	for _, d := range []int64{-1, 0, 1} {
		s := uint64(int64(cur) + d) //nolint:gosec // test values
		got, ok := Verify(secret, Code(secret, s), now, 0)
		if !ok || got != s {
			t.Fatalf("step %+d: %d %v", d, got, ok)
		}
		// Replay: the same step and every step below the last accepted one.
		if _, ok := Verify(secret, Code(secret, s), now, s); ok {
			t.Fatalf("step %+d accepted again", d)
		}
		if _, ok := Verify(secret, Code(secret, s), now, s+1); ok {
			t.Fatalf("step %+d accepted below the last step", d)
		}
	}
	for _, d := range []int64{-3, -2, 2, 3} {
		s := uint64(int64(cur) + d) //nolint:gosec // test values
		if Code(secret, s) == Code(secret, cur) || Code(secret, s) == Code(secret, cur-1) || Code(secret, s) == Code(secret, cur+1) {
			continue // a 10^-6 collision with a window code
		}
		if _, ok := Verify(secret, Code(secret, s), now, 0); ok {
			t.Fatalf("step %+d outside the window accepted", d)
		}
	}
	// The step accepted for a code valid at the current step after the last
	// one was the previous step.
	if got, ok := Verify(secret, Code(secret, cur), now, cur-1); !ok || got != cur {
		t.Fatalf("%d %v", got, ok)
	}
	for _, bad := range []string{"", "12345", "1234567", " 123456", "12345a", "١٢٣٤٥٦", "-12345", "+12345", "123 45"} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("%q parsed", bad)
		}
		if _, ok := Verify(secret, bad, now, 0); ok {
			t.Fatalf("%q verified", bad)
		}
	}
	if _, ok := Verify(secret, Code(secret, 0), time.Unix(0, 0), 0); ok {
		t.Fatal("step 0 accepted with last 0")
	}
}

func TestURI(t *testing.T) {
	secret := rfcSecret
	u, err := url.Parse(URI("Halvo", "alice smith", secret))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/Halvo:alice smith" {
		t.Fatalf("%s", u)
	}
	q := u.Query()
	if q.Get("secret") != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" || q.Get("issuer") != "Halvo" ||
		q.Get("digits") != "6" || q.Get("period") != "30" || q.Get("algorithm") != "SHA1" {
		t.Fatalf("%v", q)
	}
	if strings.Contains(q.Get("secret"), "=") {
		t.Fatal("padding in the secret")
	}
	if len(NewSecret()) != SecretBytes {
		t.Fatal("secret length")
	}
}

// FuzzTotpInput is SPEC-0009 AC-12 (TOTP): arbitrary code input never
// panics, only exactly six ASCII digits parse, and Verify accepts nothing
// that Parse refuses and nothing outside the ±1 window.
// AC: SPEC-0009 AC-12
func FuzzTotpInput(f *testing.F) {
	for _, s := range []string{"123456", "000000", "999999", "", "12345", "1234567", "12345\x00", "١٢٣٤٥٦", "12 456", strings.Repeat("9", 4096)} {
		f.Add(s, int64(1_800_000_000), uint64(0))
	}
	secret := []byte("fuzz-secret-of-twenty")
	f.Fuzz(func(t *testing.T, input string, unix int64, last uint64) {
		code, err := Parse(input)
		if err == nil {
			if len(code) != Digits || code != input {
				t.Fatalf("Parse(%q) = %q", input, code)
			}
			for i := 0; i < len(code); i++ {
				if code[i] < '0' || code[i] > '9' {
					t.Fatalf("Parse(%q) accepted a non-digit", input)
				}
			}
		}
		now := time.Unix(unix%(1<<40), 0)
		step, ok := Verify(secret, input, now, last)
		if !ok {
			return
		}
		if err != nil {
			t.Fatalf("Verify accepted %q that Parse refused", input)
		}
		cur := Step(now)
		if step <= last || step+Skew < cur || step > cur+Skew || Code(secret, step) != input {
			t.Fatalf("Verify(%q) accepted step %d (now %d, last %d)", input, step, cur, last)
		}
	})
}
