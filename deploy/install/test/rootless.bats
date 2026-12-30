#!/usr/bin/env bats
# node.sh --docker-mode rootless with stubbed system tools (SPEC-0017 D15).
# The user and its ID ranges are real ones of the test container.

load helpers

PANEL=https://panel.example.com
TOKEN=hnt_0123456789abcdefghijklmnop

setup() {
	require_container
	setup_root
	make_key
	make_release 1.2.3
	load_script node.sh
	mkdir -p "$T/etc/systemd/system" "$T/etc/modules-load.d"
	remove_user
	mkdir -p "$T/masked" "$T/active"
	write_stub systemctl <<'STUB'
case "$1" in
mask) for unit in "${@:2}"; do touch "$T/masked/$unit"; done ;;
is-enabled) if [[ -e "$T/masked/$2" ]]; then echo masked; else echo enabled; fi; exit 1 ;;
is-active)
	case "${!#}" in
	docker* | containerd*)
		if [[ -e "$T/active/${!#}" ]]; then echo active; else echo inactive; exit 3; fi ;;
	*) [[ -f "$T/halvod-started" ]] || exit 3 ;;
	esac ;;
show) echo 1234 ;;
restart) [[ "$2" != halvod.service ]] || touch "$T/halvod-started" ;;
esac
STUB
	write_stub modprobe </dev/null
	write_stub loginctl </dev/null
	write_stub dockerd-rootless-setuptool.sh <<'STUB'
env | cut -d= -f1 | sort | tr '\n' ' ' >"$T/setuptool.env"
printf '%s\n' "$HOME" "$XDG_RUNTIME_DIR" >"$T/setuptool.dirs"
exit "${SETUPTOOL_RC:-0}"
STUB
	# as_rootless sets a PATH of its own, without the stubs.
	write_stub runuser <<'STUB'
[[ "$1 $2 $3 $4 $5" == "-u halvo-docker -- env -i" ]] || { echo "unexpected runuser $*" >&2; exit 2; }
shift 6
exec env -i PATH="$T/../stubs:/usr/sbin:/usr/bin:/sbin:/bin" "$@"
STUB
}

teardown() {
	remove_user
}

remove_user() {
	local user
	for user in halvo-docker halvo-test; do
		if getent passwd "$user" >/dev/null; then userdel "$user"; fi
	done
	touch /etc/subuid /etc/subgid
	sed -i '/^\(halvo-docker\|halvo-test\):/d' /etc/subuid /etc/subgid
}

line_of() { grep -n -m 1 -- "$1" "$STUBLOG" | cut -d: -f1; }

# Task: TASK-0585 AC-01
@test "a rootless node: Docker runs as its own user before halvod enrolls and starts" {
	printf 'halvo-test:200000:65536\n' >>/etc/subuid
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
	[ "$status" -eq 0 ] || fail "$output"
	local uid mask apt linger start tool enroll module
	uid=$(getent passwd halvo-docker | cut -d: -f3)
	((uid > 0))
	[ "$(getent passwd halvo-docker | cut -d: -f6,7)" = "$T/var/lib/halvo-docker:/usr/sbin/nologin" ]
	[ "$(stat -c %a "$T/var/lib/halvo-docker")" = 700 ]
	# One range that nobody else has, the same for users and groups.
	[ "$(grep -c '^halvo-docker:' /etc/subuid)" = 1 ]
	grep -qx 'halvo-docker:327680:65536' /etc/subuid
	grep -qx 'halvo-docker:327680:65536' /etc/subgid
	# The Docker that runs as root never starts.
	mask=$(line_of 'systemctl mask docker.service docker.socket containerd.service')
	apt=$(line_of 'apt-get install .* docker-ce docker-ce-cli containerd.io docker-ce-rootless-extras uidmap slirp4netns dbus-user-session .*halvod\.deb')
	linger=$(line_of 'loginctl enable-linger halvo-docker')
	start=$(line_of "systemctl start user@$uid.service")
	tool=$(line_of 'dockerd-rootless-setuptool.sh install')
	enroll=$(line_of 'halvod enroll')
	((mask < apt && apt < linger && linger < start && start < tool && tool < enroll)) || fail "order: $mask $apt $linger $start $tool $enroll"
	run grep -E 'setup-docker|restart docker|sysctl' "$STUBLOG"
	[ "$status" -eq 1 ]
	[ ! -e "$DOCKER_DAEMON_JSON" ]
	[ ! -e "$DAEMON_STATE_DIR/.docker-installed-by-halvo" ]
	[ -e "$DAEMON_STATE_DIR/.docker-rootless-by-halvo" ]
	# Its settings, and nothing of root's environment.
	[ "$(cat "$T/setuptool.dirs")" = "$T/var/lib/halvo-docker"$'\n'"/run/user/$uid" ]
	run grep -E 'TOKEN|PANEL|SUDO' "$T/setuptool.env"
	[ "$status" -eq 1 ]
	grep -q '"userland-proxy": false' "$T/var/lib/halvo-docker/.config/docker/daemon.json"
	grep -qx 'Environment=DOCKERD_ROOTLESS_ROOTLESSKIT_NET=slirp4netns DOCKERD_ROOTLESS_ROOTLESSKIT_PORT_DRIVER=builtin' "$T/var/lib/halvo-docker/.config/systemd/user/docker.service.d/halvo.conf"
	run grep -r 'LOOPBACK' "$T/var/lib/halvo-docker" "$T/etc"
	[ "$status" -eq 1 ]
	grep -qx 'Delegate=cpu cpuset io memory pids' "$T/etc/systemd/system/user@$uid.service.d/halvo.conf"
	grep -qx "After=user@$uid.service" "$T/etc/systemd/system/halvod.service.d/halvo-rootless.conf"
	# Docker cannot load the modules itself, now and after a restart.
	[ "$(cat "$T/etc/modules-load.d/halvo-rootless.conf")" = $'nf_tables\nbr_netfilter' ]
	for module in nf_tables br_netfilter; do
		(($(line_of "modprobe $module") < tool)) || fail "$module is not loaded before Docker starts"
	done
	grep -qx 'HALVOD_DOCKER_MODE=rootless' "$ETC_DIR/halvod.env"
	grep -qx "HALVOD_DOCKER_HOST=unix:///run/user/$uid/docker.sock" "$ETC_DIR/halvod.env"
}

# Task: TASK-0585 AC-01
@test "without --docker-mode rootless nothing of it happens" {
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	run grep -E 'rootless|uidmap|slirp4netns|linger|modprobe|mask|user@' "$STUBLOG"
	[ "$status" -eq 1 ]
	run grep DOCKER "$ETC_DIR/halvod.env"
	[ "$status" -eq 1 ]
	run getent passwd halvo-docker
	[ "$status" -ne 0 ]
	[ -z "$(find "$T/etc/systemd" "$T/etc/modules-load.d" -type f)" ]
}

# Task: TASK-0585 AC-01
@test "a re-run keeps the rootless mode, its user, its settings and its packages" {
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
	[ "$status" -eq 0 ] || fail "$output"
	local env ids json="$T/var/lib/halvo-docker/.config/docker/daemon.json" args
	printf '{"userland-proxy": false, "log-level": "warn"}\n' >"$json"
	env=$(sha256sum "$ETC_DIR/halvod.env" "$json")
	ids=$(cat /etc/passwd /etc/subuid /etc/subgid | sha256sum)
	for args in "" "--docker-mode rootless"; do
		: >"$STUBLOG"
		# shellcheck disable=SC2086
		run_main --panel "$PANEL" $args
		[ "$status" -eq 0 ] || fail "$output"
		[ "$env" = "$(sha256sum "$ETC_DIR/halvod.env" "$json")" ]
		[ "$ids" = "$(cat /etc/passwd /etc/subuid /etc/subgid | sha256sum)" ]
		grep -q 'dockerd-rootless-setuptool.sh install' "$STUBLOG"
		run grep -E 'apt-get install|setup-docker|halvod enroll' "$STUBLOG"
		[ "$status" -eq 1 ] || fail "$output"
	done
}

# Task: TASK-0585 AC-01
@test "a run that failed in between can be repeated" {
	set_knob SETUPTOOL_RC=1
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
	[ "$status" -eq 1 ]
	assert_contains "$output" "Docker cannot run as halvo-docker on this server"
	run grep -E 'halvod enroll|restart halvod' "$STUBLOG"
	[ "$status" -eq 1 ]
	set_knob SETUPTOOL_RC=0
	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	grep -q 'halvod enroll' "$STUBLOG"
	run grep 'setup-docker' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# Task: TASK-0585 AC-01
@test "the rootless mode is refused next to another Docker, on a node with the other mode and with a wrong value" {
	: >"$T/dpkg/docker.io"
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
	[ "$status" -eq 1 ]
	assert_contains "$output" "needs a server without Docker"
	rm "$T/dpkg/docker.io"
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode podman
	[ "$status" -eq 1 ]
	assert_contains "$output" "--docker-mode must be root or rootless"
	[ ! -e "$DAEMON_STATE_DIR" ]
	run getent passwd halvo-docker
	[ "$status" -ne 0 ]

	run_main --panel "$PANEL" --token "$TOKEN"
	[ "$status" -eq 0 ] || fail "$output"
	: >"$STUBLOG"
	run_main --panel "$PANEL" --docker-mode rootless
	[ "$status" -eq 1 ]
	assert_contains "$output" "this node is set up with --docker-mode root, which cannot be changed"
	run grep -E 'apt-get|mask' "$STUBLOG"
	[ "$status" -eq 1 ]
}

# The rootless mode takes the services of Docker and containerd away, so nothing
# of them may belong to somebody else, also on a second run.
#
# Task: TASK-0585 AC-01
@test "a Docker or containerd of somebody else is refused before anything changes" {
	refused() { # TEXT
		local accounts
		accounts=$(cat /etc/passwd /etc/subuid /etc/subgid | sha256sum)
		: >"$STUBLOG"
		run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
		[ "$status" -eq 1 ] || fail "$output"
		assert_contains "$output" "$1"
		run grep -E 'apt-get|systemctl (mask|stop|start|restart|disable)|useradd|loginctl' "$STUBLOG"
		[ "$status" -eq 1 ] || fail "$output"
		[ "$accounts" = "$(cat /etc/passwd /etc/subuid /etc/subgid | sha256sum)" ]
	}
	local name
	for name in containerd containerd.io docker-ce docker.io; do
		: >"$T/dpkg/$name"
		refused "is installed here"
		rm "$T/dpkg/$name"
	done
	for name in docker.service docker.socket containerd.service; do
		: >"$T/active/$name"
		refused "$name runs here"
		rm "$T/active/$name"
	done
	[ ! -e "$DAEMON_STATE_DIR" ]
	# A run that failed leaves its marker. Then the operator installs Docker.
	mkdir -p "$DAEMON_STATE_DIR"
	: >"$ROOTLESS_MARKER"
	: >"$T/dpkg/docker-ce"
	refused "docker.service is not masked"
	# The same after a run that got further.
	touch "$T/masked/docker.service" "$T/masked/docker.socket"
	refused "containerd.service is not masked"
	touch "$T/masked/containerd.service" "$T/active/docker.service"
	refused "docker.service runs here"
}

# Task: TASK-0585 AC-01
@test "a user halvo-docker, its group or its home of somebody else is refused" {
	local home="$T/var/lib/halvo-docker" what
	for what in user group home link; do
		case "$what" in
		user) useradd --no-create-home --user-group --shell /bin/bash halvo-docker ;;
		group) groupadd halvo-docker ;;
		home) mkdir -p "$home" ;;
		link) mkdir -p "$(dirname "$home")" && ln -s /nowhere "$home" ;;
		esac
		: >"$STUBLOG"
		run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
		[ "$status" -eq 1 ] || fail "$what: $output"
		assert_contains "$output" "but this script did not create it"
		run grep -E 'apt-get|systemctl mask|loginctl' "$STUBLOG"
		[ "$status" -eq 1 ] || fail "$what: $output"
		[ ! -e "$DAEMON_STATE_DIR" ]
		case "$what" in
		user) userdel halvo-docker ;;
		group) groupdel halvo-docker ;;
		home) rmdir "$home" ;;
		link) rm "$home" ;;
		esac
	done
}

# Task: TASK-0585 AC-01
@test "the range of IDs is free in both files and among the users and groups" {
	local a="$T/a" b="$T/b" passwd=$'root:x:0:0:root:/root:/bin/bash\n' group=$'root:x:0:\n'
	getent() { case "$1" in passwd) printf '%s' "$passwd" ;; group) printf '%s' "$group" ;; esac; }
	range() { taken_ids "$a" "$b" | free_subid_range; }
	: >"$a"
	[ "$(range)" = 131072 ]
	printf 'x:100000:65536\ny:not:a:line\n' >"$a"
	printf 'x:100000:65536\nz:300000:100000\n' >"$b"
	[ "$(range)" = 458752 ]
	passwd+=$'u:x:458752:100::/:\n'
	[ "$(range)" = 524288 ]
	passwd+=$'v:x:1000:600000::/:\n'
	[ "$(range)" = 655360 ]
	group+=$'g:x:700000:u,v\n'
	[ "$(range)" = 720896 ]
	printf 'x:2147400000:65536\n' >"$b"
	run range
	[ "$status" -eq 1 ]
}

# Task: TASK-0585 AC-01
@test "the range of IDs is behind a user that exists" {
	useradd --system --no-create-home -u 200000 halvo-test
	run_main --panel "$PANEL" --token "$TOKEN" --docker-mode rootless
	[ "$status" -eq 0 ] || fail "$output"
	grep -qx 'halvo-docker:262144:65536' /etc/subuid
	grep -qx 'halvo-docker:262144:65536' /etc/subgid
}
