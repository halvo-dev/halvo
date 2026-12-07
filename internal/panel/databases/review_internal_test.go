package databases

import "testing"

func TestFingerprintCompatibilityAndSessionScope(t *testing.T) {
	for _, versions := range [][2]string{{"8.0", "8.0.46-ubuntu0.26.04.1"}, {"10.11.18-MariaDB", "5.5.5-10.11.19-MariaDB"}} {
		a := Fingerprint{Engine: "mysql", Version: versions[0], GrantEscape: "escaped"}
		b := a
		b.Version = versions[1]
		if err := CheckFingerprint(a, b); err != nil {
			t.Fatalf("patch/package change was fenced: %v", err)
		}
		for _, changed := range []Fingerprint{{Engine: a.Engine, Version: "8.1.0", GrantEscape: a.GrantEscape}, {Engine: "other", Version: b.Version, GrantEscape: a.GrantEscape}, {Engine: a.Engine, Version: b.Version, GrantEscape: "literal"}} {
			if CheckFingerprint(a, changed) == nil {
				t.Fatal("incompatible fingerprint was accepted")
			}
		}
	}
	for _, tc := range []struct {
		grant         string
		process, kill bool
	}{
		{"GRANT ALL PRIVILEGES ON *.* TO 'root'@'%' WITH GRANT OPTION", true, true},
		{"GRANT PROCESS, SUPER ON *.* TO 'admin'@'%'", true, true},
		{"GRANT CONNECTION_ADMIN ON *.* TO 'admin'@'%'", false, true},
		{"GRANT PROCESS, CONNECTION ADMIN ON *.* TO `admin`@`%`", true, true},
		{"GRANT PROCESS ON *.* TO 'admin'@'%'", true, false},
		{"GRANT ALL PRIVILEGES ON `tenant`.* TO 'admin'@'%'", false, false},
	} {
		p, k := sessionControlGrant(tc.grant)
		if p != tc.process || k != tc.kill {
			t.Fatalf("session privileges: %q", tc.grant)
		}
	}
}
