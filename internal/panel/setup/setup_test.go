package setup_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/setup"
	"github.com/halvo/halvo/internal/shared/secret"
)

func code(t *testing.T, err error) apierrors.Code {
	t.Helper()
	var pe *problem.Error
	if errors.As(err, &pe) {
		return pe.Code
	}
	if err == nil {
		return ""
	}
	t.Fatalf("not a problem: %v", err)
	return ""
}

func TestNormalizeCodeAndBucket(t *testing.T) {
	for in, ok := range map[string]bool{"ABCD-EFGH-2345": true, "abcd efgh 2345": true, "ABCDEFGH2345": true,
		"ABCD-EFGH-234": false, "ABCD-EFGH-23456": false, "ABCD-EFGH-1234": false, "": false} {
		if _, got := setup.NormalizeCode(in); got != ok {
			t.Errorf("NormalizeCode(%q) = %v", in, got)
		}
	}
	if setup.Bucket(netip.MustParseAddr("2001:db8:1:2:3::4")) != setup.Bucket(netip.MustParseAddr("2001:db8:1:2:ffff::1")) {
		t.Error("one /64 must share a bucket")
	}
	if setup.Bucket(netip.MustParseAddr("2001:db8:1:2::1")) == setup.Bucket(netip.MustParseAddr("2001:db8:1:3::1")) {
		t.Error("two /64 must not share a bucket")
	}
	if setup.Bucket(netip.MustParseAddr("::ffff:192.0.2.1")) != "192.0.2.1" {
		t.Error("mapped IPv4 is the IPv4 bucket")
	}
}

// SPEC-0012 D35, T-I01, S-09: 5 failures per bucket per 15 minutes, no
// global lockout; beyond 20 failures from all buckets every attempt waits
// 2 s (recorded, not slept); the right code still works for everyone.
func TestSetupCodeLimitsWithoutLockout(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	ctx := context.Background()
	svc := p.App.Setup
	if _, _, err := svc.CreateSession(ctx, secret.New("AAAA-AAAA-AAAA"), netip.MustParseAddr("192.0.2.1")); code(t, err) != apierrors.SetupNotInitialized {
		t.Fatalf("before the code: %v", err)
	}
	right, _, err := svc.IssueCode(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	wrong := secret.New("AAAA-AAAA-AAAA")
	if right.Reveal() == wrong.Reveal() {
		wrong = secret.New("BBBB-BBBB-BBBB")
	}
	a := netip.MustParseAddr("192.0.2.1")
	for i := 0; i < setup.FailuresPerBucket; i++ {
		if _, _, err := svc.CreateSession(ctx, wrong, a); code(t, err) != apierrors.SetupCodeInvalid {
			t.Fatalf("failure %d: %v", i, err)
		}
	}
	if _, _, err := svc.CreateSession(ctx, right, a); code(t, err) != apierrors.RateLimited {
		t.Fatalf("sixth attempt of the bucket: %v", err)
	}
	// Another bucket is unaffected.
	if _, _, err := svc.CreateSession(ctx, right, netip.MustParseAddr("192.0.2.2")); err != nil {
		t.Fatalf("other IP: %v", err)
	}
	// After the window the bucket may try again.
	p.Clock.Advance(setup.FailureWindow)
	if _, _, err := svc.CreateSession(ctx, right, a); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	// 20 failures from many buckets: no delay up to the threshold, then a
	// 2 s delay per attempt, never a lockout.
	_ = p.Waits.Take()
	for i := 0; i < setup.GlobalFailures; i++ {
		ip := netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})
		if _, _, err := svc.CreateSession(ctx, wrong, ip); code(t, err) != apierrors.SetupCodeInvalid {
			t.Fatalf("global failure %d: %v", i, err)
		}
	}
	if w := p.Waits.Take(); len(w) != 0 {
		t.Fatalf("delayed below the threshold: %v", w)
	}
	if _, _, err := svc.CreateSession(ctx, right, netip.MustParseAddr("203.0.113.9")); err != nil {
		t.Fatalf("the right code over the threshold: %v", err)
	}
	if w := p.Waits.Take(); len(w) != 1 || w[0] != 2*time.Second {
		t.Fatalf("global delay: %v", w)
	}
}
