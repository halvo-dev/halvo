#!/usr/bin/env bats
# TASK-0421 AC-03: startup success checks with no root, Docker or systemd.

setup() {
	# shellcheck disable=SC1090
	source <(sed -e '$d' -e 's/^set -euo pipefail$/:/' "$BATS_TEST_DIRNAME/../node.sh")
	LOG_FILE="$BATS_TEST_TMPDIR/install.log"
	ETC_DIR="$BATS_TEST_TMPDIR"
	printf 'HALVOD_LISTEN=:9443\n' >"$ETC_DIR/halvod.env"
	HALVOD_BIN="$BATS_TEST_TMPDIR/halvod"
	printf '#!/bin/sh\nexit 0\n' >"$HALVOD_BIN"
	chmod +x "$HALVOD_BIN"
	ACTIVE=0 MAIN_PID=1234 SOCKET_PID=1234
	systemctl() {
		case "$1" in
		is-active) return "$ACTIVE" ;;
		show) printf '%s\n' "$MAIN_PID" ;;
		esac
	}
	ss() {
		[[ "$2" == 'sport = :9443' ]] || return 1
		printf 'LISTEN 0 4096 *:9443 *:* users:(("halvod",pid=%s,fd=5))\n' "$SOCKET_PID"
	}
	# The real wait is bounded; tests advance through attempts without delay.
	sleep() { :; }
	strict() { set -euo pipefail; "$@"; }
}

@test "healthy active daemon with its own API listener succeeds" {
	run strict check_daemon
	[ "$status" -eq 0 ]
	[[ "$output" == *'halvod is running'* ]]
}

@test "inactive daemon, missing PID and a foreign listener never report success" {
	ACTIVE=3
	run strict check_daemon
	[ "$status" -eq 1 ]
	[[ "$output" != *'halvod is running'* ]]
	ACTIVE=0 MAIN_PID=0
	run strict check_daemon
	[ "$status" -eq 1 ]
	MAIN_PID=1234 SOCKET_PID=4321
	run strict check_daemon
	[ "$status" -eq 1 ]
	[[ "$output" == *'journalctl -u halvod.service'* ]]
	[[ "$output" != *'halvod is running'* ]]
}

# doctor_says makes a doctor that knows more once the daemon listens, as the
# state of the server network, and else prints and returns what it is given.
doctor_says() {
	cat >"$HALVOD_BIN" <<-SH
		#!/bin/sh
		[ -f "$BATS_TEST_TMPDIR/listening" ] || { echo "memory ok"; exit 1; }
		echo "$2"
		exit $1
	SH
	ss() {
		: >"$BATS_TEST_TMPDIR/listening"
		printf 'users:(("halvod",pid=%s,fd=5))\n' "$SOCKET_PID"
	}
}

# TASK-0729 AC-01
@test "a failure that only the running daemon knows ends the installation" {
	doctor_says 2 'bridge_network failed: set HALVOD_BRIDGE_IPV4_SUBNET'
	run strict check_daemon
	[ "$status" -eq 1 ]
	[[ "$output" == *'bridge_network failed: set HALVOD_BRIDGE_IPV4_SUBNET'*'Error: halvod doctor failed'* ]]
	[[ "$output" != *'halvod is running'* ]]
	[[ "$output" != *'memory ok'* ]]
}

# TASK-0729 AC-02
@test "a daemon that does not become ready still gets its doctor" {
	MAIN_PID=0
	for doctor in 0 1; do
		printf '#!/bin/sh\necho "what the doctor knows"\nexit %s\n' "$doctor" >"$HALVOD_BIN"
		run strict check_daemon
		[ "$status" -eq 1 ]
		[[ "$output" == *'what the doctor knows'*'Error: halvod did not become ready on port 9443'*'journalctl -u halvod.service'* ]]
		[[ "$output" != *'halvod is running'* ]]
	done
	printf '#!/bin/sh\necho "quota directories: wrong mode"\nexit 2\n' >"$HALVOD_BIN"
	run strict check_daemon
	[ "$status" -eq 1 ]
	[[ "$output" == *'quota directories: wrong mode'*'Error: halvod doctor failed'* ]]
	# A listen address that is no address keeps its own message.
	printf '#!/bin/sh\necho "what the doctor knows"\n' >"$HALVOD_BIN"
	printf 'HALVOD_LISTEN=:none\n' >"$ETC_DIR/halvod.env"
	run strict check_daemon
	[ "$status" -eq 1 ]
	[[ "$output" == *'what the doctor knows'*'Error: invalid halvod API listen port: none'* ]]
}

# TASK-0729 AC-03, AC-04
@test "a good node ends with success, its warnings and its range" {
	doctor_says 1 'bridge_subnet ok (the servers of this node are in 172.16.208.0/20)'
	for run in first second; do
		run strict check_daemon
		[ "$status" -eq 0 ]
		[[ "$output" == *'172.16.208.0/20'*'halvod doctor reported warnings'*'halvod is running'* ]]
	done
	doctor_says 0 'all ok'
	run strict check_daemon
	[ "$status" -eq 0 ]
	[[ "$output" != *'warnings'* ]]
}

# TASK-0729
@test "the installation ends with the check of the daemon it started" {
	run bash -c "sed -n '/^main() {/,/^}/p' \"\$1\" | grep -oE '(start_daemon|check_node_firewall|check_daemon|wait_daemon|run_doctor|print_uninstall_hint)' | tr '\n' ' '" _ "$BATS_TEST_DIRNAME/../node.sh"
	[ "$output" = 'start_daemon check_node_firewall check_daemon print_uninstall_hint ' ]
}

@test "daemon can become ready on a later attempt and must still be active" {
	ss() {
		if [[ -f "$BATS_TEST_TMPDIR/attempt" ]]; then
			printf 'users:(("halvod",pid=1234,fd=5))\n'
		fi
		: >"$BATS_TEST_TMPDIR/attempt"
	}
	run strict wait_daemon
	[ "$status" -eq 0 ]
	systemctl() {
		case "$1" in
		show) printf '1234\n' ;;
		is-active)
			[[ ! -f "$BATS_TEST_TMPDIR/active" ]] || return 3
			: >"$BATS_TEST_TMPDIR/active"
			;;
		esac
	}
	run strict wait_daemon
	[ "$status" -eq 1 ]
}

@test "doctor failure stops installation and warnings remain visible" {
	printf '#!/bin/sh\necho "quota directories: wrong mode"\nexit 2\n' >"$HALVOD_BIN"
	run strict run_doctor
	[ "$status" -eq 1 ]
	[[ "$output" == *'quota directories: wrong mode'* ]]
	printf '#!/bin/sh\nexit 1\n' >"$HALVOD_BIN"
	run strict run_doctor
	[ "$status" -eq 0 ]
	[[ "$output" == *'halvod doctor reported warnings'* ]]
}

@test "doctor logging failure is fatal even if doctor only warns" {
	printf '#!/bin/sh\nexit 1\n' >"$HALVOD_BIN"
	LOG_FILE="$BATS_TEST_TMPDIR/missing/install.log"
	run strict run_doctor
	[ "$status" -eq 1 ]
	[[ "$output" == *'cannot record halvod doctor output'* ]]
}

@test "quota recommendation repairs the mounted root before restarting" {
	OPT_SERVERS_DIR="$BATS_TEST_TMPDIR/data path"
	mkdir -p "$OPT_SERVERS_DIR"
	findmnt() {
		case "$*" in
		*FSTYPE*) echo ext4 ;;
		*OPTIONS*) echo rw ;;
		esac
	}
	run strict check_servers_dir
	[ "$status" -eq 0 ]
	[[ "$output" == *"sudo mount '$OPT_SERVERS_DIR' && sudo chown 0:0 -- '$OPT_SERVERS_DIR' && sudo chmod 0700 -- '$OPT_SERVERS_DIR' && sudo systemctl restart halvod"* ]]
}
