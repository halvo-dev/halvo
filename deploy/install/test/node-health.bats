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
	run strict wait_daemon
	[ "$status" -eq 0 ]
	[[ "$output" == *'halvod is running'* ]]
}

@test "inactive daemon, missing PID and a foreign listener never report success" {
	ACTIVE=3
	run strict wait_daemon
	[ "$status" -eq 1 ]
	[[ "$output" != *'halvod is running'* ]]
	ACTIVE=0 MAIN_PID=0
	run strict wait_daemon
	[ "$status" -eq 1 ]
	MAIN_PID=1234 SOCKET_PID=4321
	run strict wait_daemon
	[ "$status" -eq 1 ]
	[[ "$output" == *'journalctl -u halvod.service'* ]]
	[[ "$output" != *'halvod is running'* ]]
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
