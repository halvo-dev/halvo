#!/usr/bin/env bats
# Firewall diagnosis of both installers (audit J-10, TASK-0223): an active
# ufw or firewalld that does not allow the configured ports is reported
# with the exact allow commands; only --open-firewall changes it, and the
# change is verified.

load helpers

PANEL=https://panel.example.com
TOKEN=hnt_0123456789abcdefghijklmnop

setup() {
	require_container
	setup_root
	make_key
	make_release 1.2.3
}

node() {
	load_script node.sh
	run_main --panel "$PANEL" --token "$TOKEN" "$@"
}

panel() {
	load_script install.sh
	run_main "$@"
}

@test "node: without an active ufw or firewalld nothing is printed or run" {
	ufw_stub
	firewalld_stub
	node
	[ "$status" -eq 0 ] || fail "$output"
	refute_contains "$output" "Firewall"
	refute_contains "$output" "ufw allow"
	run grep -E '^(ufw|firewall-cmd) .*(allow|add-port)' "$STUBLOG"
	[ "$status" -eq 1 ]
}

@test "node: an active ufw gets the exact allow commands and is never changed" {
	ufw_stub enabled
	node
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "ufw is active and does not allow 8443/tcp, 2022/tcp"
	assert_contains "$output" "  sudo ufw allow 8443/tcp"
	assert_contains "$output" "  sudo ufw allow 2022/tcp"
	assert_contains "$output" "--open-firewall"
	assert_contains "$output" "bypass ufw"
	run grep -E '^ufw allow' "$STUBLOG"
	[ "$status" -eq 1 ]
	[ ! -s "$T/etc/ufw/user.rules" ]
}

@test "node: ports ufw already allows are not listed" {
	ufw_stub enabled
	printf '### tuple ### allow tcp 8000:9000 0.0.0.0/0 any 0.0.0.0/0 in\n' >"$T/etc/ufw/user.rules"
	node
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "does not allow 2022/tcp"
	refute_contains "$output" "ufw allow 8443/tcp"
	printf '### tuple ### allow tcp 2022 ::/0 any ::/0 in\n' >"$T/etc/ufw/user6.rules"
	node
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "Firewall: ufw is active and allows 8443/tcp, 2022/tcp"
	refute_contains "$output" "sudo ufw allow"
}

@test "node: --open-firewall opens the missing ports in ufw and verifies them" {
	ufw_stub enabled
	printf '### tuple ### allow tcp 2022 0.0.0.0/0 any 0.0.0.0/0 in\n' >"$T/etc/ufw/user.rules"
	node --open-firewall
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "Firewall: ufw now allows 8443/tcp"
	grep -qx 'ufw allow 8443/tcp' "$STUBLOG"
	run grep -x 'ufw allow 2022/tcp' "$STUBLOG"
	[ "$status" -eq 1 ]
	# The firewall is opened after the daemon starts and before the doctor.
	[ "$(grep -nE '^(systemctl restart halvod|ufw allow|halvod doctor)' "$STUBLOG" | cut -d: -f2 | cut -d' ' -f1-2 | tr '\n' ,)" = "systemctl restart,ufw allow,halvod doctor," ]
}

@test "node: --open-firewall fails when ufw still blocks a port afterwards" {
	ufw_stub enabled
	UFW_ALLOW_NOOP=1 node --open-firewall
	[ "$status" -eq 1 ]
	assert_contains "$output" "ufw still does not allow 8443/tcp"
}

@test "node: the configured listeners decide the ports; loopback and disabled SFTP are left out" {
	ufw_stub enabled
	load_script node.sh
	mkdir -p "$ETC_DIR"
	printf 'HALVOD_LISTEN=":9443"\nHALVOD_SFTP_LISTEN=\n' >"$ETC_DIR/halvod.env"
	node
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "does not allow 9443/tcp"
	refute_contains "$output" "2022/tcp"
	printf 'HALVOD_LISTEN=127.0.0.1:8443\nHALVOD_SFTP_LISTEN=[::1]:2022\n' >"$ETC_DIR/halvod.env"
	node
	[ "$status" -eq 0 ] || fail "$output"
	refute_contains "$output" "sudo ufw allow"
}

@test "node: --tls-acme-domain moves the data path to 443" {
	ufw_stub enabled
	node --tls-acme-domain node1.example.com
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "does not allow 443/tcp, 2022/tcp"
}

@test "node: an active firewalld gets permanent and runtime commands, never a reload" {
	firewalld_stub running
	node
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "firewalld is active and does not allow 8443/tcp, 2022/tcp"
	assert_contains "$output" "  sudo firewall-cmd --permanent --add-port=8443/tcp --add-port=2022/tcp"
	assert_contains "$output" "  sudo firewall-cmd --add-port=8443/tcp --add-port=2022/tcp"
	[ ! -s "$T/firewalld.runtime" ]
	node --open-firewall
	[ "$status" -eq 0 ] || fail "$output"
	[ "$(sort "$T/firewalld.runtime" | tr '\n' ' ')" = "2022/tcp 8443/tcp " ]
	[ "$(sort "$T/firewalld.permanent" | tr '\n' ' ')" = "2022/tcp 8443/tcp " ]
	run grep -e '--reload' "$STUBLOG"
	[ "$status" -eq 1 ]
	FIREWALLD_ADD_NOOP=1 node --open-firewall
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "firewalld is active and allows"
}

@test "node: --open-firewall fails when firewalld still blocks a port afterwards" {
	firewalld_stub running
	FIREWALLD_ADD_NOOP=1 node --open-firewall
	[ "$status" -eq 1 ]
	assert_contains "$output" "firewalld still does not allow 8443/tcp"
}

@test "panel: an active ufw gets the commands for 443 and 80" {
	ufw_stub enabled
	panel
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "ufw is active and does not allow 443/tcp, 80/tcp"
	assert_contains "$output" "  sudo ufw allow 443/tcp"
	assert_contains "$output" "  sudo ufw allow 80/tcp"
	refute_contains "$output" "bypass ufw"
	# The commands come before the setup code.
	printf '%s\n' "$output" >"$T/out"
	[ "$(grep -n 'sudo ufw allow 443/tcp' "$T/out" | cut -d: -f1)" -lt "$(grep -n 'Setup code:' "$T/out" | cut -d: -f1)" ] || fail "$output"
	run grep -E '^ufw allow' "$STUBLOG"
	[ "$status" -eq 1 ]

}

@test "panel: custom ports and an existing halvo.env decide the ports" {
	ufw_stub enabled
	panel --https-port 8444 --http-port 8081
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "does not allow 8444/tcp, 8081/tcp"
	panel
	[ "$status" -eq 0 ] || fail "$output"
	assert_contains "$output" "does not allow 8444/tcp, 8081/tcp"
}

@test "panel: --open-firewall opens and verifies; a failed change stops the installer" {
	firewalld_stub running
	printf 'service:https\n' >"$T/firewalld.runtime"
	panel --open-firewall
	[ "$status" -eq 0 ] || fail "$output"
	grep -qx 'firewall-cmd --permanent --add-port=80/tcp' "$STUBLOG"
	grep -qx 'firewall-cmd --add-port=80/tcp' "$STUBLOG"
	run grep -e '--add-port=443/tcp' "$STUBLOG"
	[ "$status" -eq 1 ]
	ufw_stub enabled
	rm "$STUBS/firewall-cmd"
	UFW_ALLOW_NOOP=1 panel --open-firewall
	[ "$status" -eq 1 ]
	assert_contains "$output" "ufw still does not allow 443/tcp"
}

@test "--open-firewall is documented in both installers' help" {
	load_script node.sh
	run usage
	assert_contains "$output" "--open-firewall"
	load_script install.sh
	run usage
	assert_contains "$output" "--open-firewall"
}
