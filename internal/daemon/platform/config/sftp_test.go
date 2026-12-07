package config

import "testing"

// SPEC-0003 § Setup: --sftp-listen defaults to :2022; "" disables SFTP; an
// invalid address is refused. Review S5: --dev defaults to loopback; an
// explicit address is kept.
func TestSftpListenFlag(t *testing.T) {
	c, err := Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443"})
	if err != nil || c.SftpListen != "127.0.0.1:2022" {
		t.Fatal("dev default", c.SftpListen, err)
	}
	c, err = Parse([]string{"run", "--tls-cert", "c", "--tls-key", "k"})
	if err != nil || c.SftpListen != ":2022" {
		t.Fatal("production default", c.SftpListen, err)
	}
	c, err = Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--sftp-listen", "0.0.0.0:2222"})
	if err != nil || c.SftpListen != "0.0.0.0:2222" {
		t.Fatal("explicit address", c.SftpListen, err)
	}
	c, err = Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--sftp-listen", ""})
	if err != nil || c.SftpListen != "" {
		t.Fatal(c.SftpListen, err)
	}
	if _, err = Parse([]string{"run", "--dev", "--listen", "127.0.0.1:8443", "--sftp-listen", "nonsense"}); err == nil {
		t.Fatal("invalid --sftp-listen accepted")
	}
}
