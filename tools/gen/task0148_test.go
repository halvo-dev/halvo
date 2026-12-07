package main

import (
	"slices"
	"testing"

	"github.com/halvo/halvo/gen/activity"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
)

// TASK-0148 FT-P1 (PRIV-NC, §4.8): the account export is a contract
// addition after SPEC-0014 (additive, S-16). The earlier exact operation
// and event counts take it out through task0148Manifest and
// task0148EventCount; TestTASK0148ContractDelta pins it.

// task0148Manifest is the one operation of FT-P1.
var task0148Manifest = []spec0011Operation{{
	ID: "exportAccount", Method: "GET", Path: "/api/client/account/export", Class: "account_mutation",
	Owner: "TASK-0148", Response: "AccountExport", Transfer: "allowed", Status: 200, Authenticated: true,
	Errors: []apierrors.Code{"account_suspended", "api_key_not_allowed", "internal", "maintenance", "mfa_required", "rate_limited", "sudo_required", "unauthorized"},
}}

func TestTASK0148ContractDelta(t *testing.T) {
	for _, op := range task0148Manifest {
		var rule *permissions.Rule
		for _, r := range permissions.Rules() {
			if r.OperationID == op.ID {
				rule = &r
			}
		}
		if rule == nil || rule.Method != op.Method || rule.Path != op.Path || !rule.Authenticated || !rule.None {
			t.Fatalf("%s rule = %+v", op.ID, rule)
		}
		if class, ok := permissions.OperationClass(op.ID); !ok || string(class) != op.Class {
			t.Errorf("%s class = %s", op.ID, class)
		}
		if codes, _ := apierrors.OperationErrors(op.ID); !slices.Equal(codes, op.Errors) {
			t.Errorf("%s errors = %v, want %v", op.ID, codes, op.Errors)
		}
	}
	d, ok := activity.Describe(activity.AccountDataExport)
	if !ok || d.Scope != "account" || !slices.Equal(d.Subjects, []string{"user"}) || len(d.Properties) != 0 ||
		d.EmittedBy != "panel/auth" || d.NodeAllowed || d.TestOnly {
		t.Fatalf("account:data.export = %+v", d)
	}
}
