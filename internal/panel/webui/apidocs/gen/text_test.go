package main

import "testing"

// Task: TASK-0591 AC-02
func TestWithoutReferences(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"SPEC-0010 D3. S-01/D9: the saving caller must hold every action permission.": "The saving caller must hold every action permission.",
		"Starts the server.": "Starts the server.",
		"kill needs server.power.stop (SPEC-0005 D31). Stop stays possible.":                                                                          "Kill needs server.power.stop. Stop stays possible.",
		"SPEC-0002 D72 (TASK-0513, implemented by TASK-0564): start answers 503.":                                                                     "Start answers 503.",
		"SPEC-0014 D20; 1 to 16 comma-separated node tags (AND).":                                                                                     "1 to 16 comma-separated node tags (AND).",
		"TASK-0093 implements this SPEC-0010 operation (D14, D31). It has no permission.":                                                             "It has no permission.",
		"TASK-0092 implements this SPEC-0010 operation through the auth.Admin services (D33; no direct auth.* writes) and authz. Absent fields stay.": "Absent fields stay.",
		"SPEC-0007; implementation owner TASK-0062.":                                                                                                  "",
		"SPEC-0014 D1.": "",
		"TASK-0508 F2-ER-09 (Wings pids_limit). The default is 512.": "The default is 512.",
		"SPEC-0017 D1; external_id wins.":                            "external_id wins.",
		"Replaces the pool (IPv4 only, D32(2)).":                     "Replaces the pool (IPv4 only).",
		"The suspension state (narrow result, D53).":                 "The suspension state (narrow result).",
		"Absent before TASK-0548.":                                   "Absent before TASK-0548.",
	} {
		if got := withoutReferences(in); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
}
