package http_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	authhttp "github.com/halvo/halvo/internal/panel/auth/http"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

var loginSeeds = []string{
	`{"identifier":"alice","password":"correct horse battery"}`,
	`{"identifier":"","password":""}`,
	`{"identifier":"a","password":"b","extra":1}`,
	`{"identifier":"a","identifier":"b","password":"x"}`,
	`{"identifier":"a","password":"x"}`,
	`{"identifier":1,"password":true}`,
	`{"identifier":"a","password":"` + strings.Repeat("p", 1025) + `"}`,
	`[` + strings.Repeat(`[`, 64) + `]`,
	`{"a":{"b":{"c":{"d":{"e":{"f":{"g":{"h":{"i":{}}}}}}}}}}`,
	`{"identifier":"a","password":"x"} trailing`,
	"\xff\xfe",
	`null`, `"x"`, `{`, ``,
}

// checkLogin decodes a login body and checks the decoder's invariants: it
// never panics, errors are public problems (bad_request or
// validation_failed), and an accepted body respects the contract limits.
func checkLogin(t *testing.T, data []byte) {
	obj, err := jsonbody.Parse(data)
	if err != nil {
		if _, ok := errors.AsType[*problem.Error](err); !ok {
			t.Fatalf("non-problem error %v", err)
		}
		return
	}
	id, pw, err := authhttp.ParseLogin(obj)
	if err != nil {
		if code := problem.CodeOf(err); code != "validation_failed" {
			t.Fatalf("login decode: %s", code)
		}
		return
	}
	if n := utf8.RuneCountInString(id); n < 1 || n > 254 {
		t.Fatalf("identifier of %d runes accepted", n)
	}
	if n := utf8.RuneCountInString(pw.Reveal()); n < 1 || n > 1024 {
		t.Fatalf("password of %d runes accepted", n)
	}
}

// FuzzLoginBody is the AC-44 target for login/JSON body decoding.
// AC: SPEC-0001 AC-44
func FuzzLoginBody(f *testing.F) {
	for _, s := range loginSeeds {
		f.Add([]byte(s))
	}
	f.Fuzz(checkLogin)
}

// TestAttackLoginBodies runs the attack corpus in `task attack`.
func TestAttackLoginBodies(t *testing.T) {
	for _, s := range loginSeeds {
		checkLogin(t, []byte(s))
	}
	// Depth bound: deeper nesting is rejected, not recursed into.
	deep := strings.Repeat(`{"a":`, 10_000) + `1` + strings.Repeat(`}`, 10_000)
	if _, err := jsonbody.Parse([]byte(deep)); problem.CodeOf(err) != "bad_request" {
		t.Fatalf("deep nesting: %v", err)
	}
}
