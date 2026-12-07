#!/usr/bin/env bats
# Every system check of both installers and its abort message (SPEC-0012
# D18, D22, AC-07; D-SYS-14, D-SYS-15).

load helpers

setup() {
	require_container
	setup_root
	make_key
}

os_release() {
	printf 'ID=%s\nVERSION_ID="%s"\n' "$1" "$2" >"$T/etc/os-release"
}

# AC: SPEC-0012 AC-07
@test "both installers accept exactly Ubuntu 24.04/26.04 and Debian 12/13" {
	local script pair
	for script in install.sh node.sh; do
		load_script "$script"
		for pair in ubuntu:24.04:noble ubuntu:26.04:resolute debian:12:bookworm debian:13:trixie; do
			IFS=: read -r id ver cn <<<"$pair"
			os_release "$id" "$ver"
			run check_os
			[ "$status" -eq 0 ]
			assert_contains "$output" "($cn)"
		done
		for pair in ubuntu:22.04 debian:11 fedora:41 alpine:3.20; do
			os_release "${pair%%:*}" "${pair#*:}"
			run check_os
			[ "$status" -eq 1 ]
			assert_contains "$output" "unsupported operating system"
			assert_contains "$output" "Ubuntu 24.04, Ubuntu 26.04, Debian 12, Debian 13"
		done
		rm "$T/etc/os-release"
		run check_os
		[ "$status" -eq 1 ]
		assert_contains "$output" "unsupported operating system"
	done
}

# AC: SPEC-0012 AC-07
@test "os-release is read, never sourced" {
	load_script install.sh
	printf 'ID=ubuntu\nVERSION_ID="24.04"\n$(touch %s/pwned)\nX=`touch %s/pwned`\n' "$T" "$T" >"$T/etc/os-release"
	run check_os
	[ "$status" -eq 0 ]
	[ ! -e "$T/pwned" ]
}

# AC: SPEC-0012 AC-07
@test "only amd64 and arm64 are supported" {
	load_script node.sh
	for a in amd64 arm64; do
		ARCH_OUT=$a run check_arch
		[ "$status" -eq 0 ]
	done
	ARCH_OUT=armhf run check_arch
	[ "$status" -eq 1 ]
	assert_contains "$output" "unsupported architecture 'armhf'; supported: amd64, arm64"
}

# AC: SPEC-0012 AC-07
@test "root, systemd and cgroup v2 are required, with the fix" {
	load_script install.sh
	ID_U=1000 run require_root
	[ "$status" -eq 1 ]
	assert_contains "$output" "run this script as root"
	rmdir "$T/run/systemd/system"
	run check_systemd
	[ "$status" -eq 1 ]
	assert_contains "$output" "systemd is not running"
	rm "$T/sys/fs/cgroup/cgroup.controllers"
	run check_cgroup2
	[ "$status" -eq 1 ]
	assert_contains "$output" "cgroup v2 is not active. Fix: add systemd.unified_cgroup_hierarchy=1"
}

# AC: SPEC-0012 AC-07
@test "memory and disk minimums abort with the numbers" {
	load_script install.sh
	printf 'MemTotal:         512000 kB\n' >"$T/proc/meminfo"
	run check_memory 900
	[ "$status" -eq 1 ]
	assert_contains "$output" "not enough memory: 500 MiB, at least 900 MiB are needed"
	printf 'MemTotal:         990000 kB\n' >"$T/proc/meminfo"
	run check_memory 900
	[ "$status" -eq 0 ]
	DF_AVAIL_KIB=$((3 * 1024 * 1024)) run check_disk "$T/var/lib/halvo" 5
	[ "$status" -eq 1 ]
	assert_contains "$output" "not enough free disk space"
	assert_contains "$output" "3 GiB, at least 5 GiB are needed"
	run check_disk "$T/var/lib/halvo" 5
	[ "$status" -eq 0 ]
}

# AC: SPEC-0012 AC-07
@test "the node needs the 2048 MiB the panel requires for enrollment" {
	load_script node.sh
	printf 'MemTotal:        1900000 kB\n' >"$T/proc/meminfo"
	run main --panel https://panel.example.com --token tok_0123456789abcdef
	[ "$status" -eq 1 ]
	assert_contains "$output" "not enough memory: 1855 MiB, at least 2048 MiB are needed"
}

# AC: SPEC-0012 AC-07
@test "busy ports 80/443 abort with the option to choose others" {
	load_script install.sh
	BUSY_PORTS="443" run check_ports
	[ "$status" -eq 1 ]
	assert_contains "$output" "port 443 is in use by another program; stop it or choose another port with --https-port"
	BUSY_PORTS="80" run check_ports
	[ "$status" -eq 1 ]
	assert_contains "$output" "with --http-port"
	OPT_HTTPS_PORT=8443 OPT_HTTP_PORT=8080 BUSY_PORTS="80 443" run check_ports
	[ "$status" -eq 0 ]
	# A re-run with the panel holding the ports is not a conflict.
	SYSTEMCTL_ACTIVE=0 BUSY_PORTS="80 443" run check_ports
	[ "$status" -eq 0 ]
}

# AC: SPEC-0012 AC-07
@test "options are validated before anything happens" {
	load_script install.sh
	local args
	for args in "--https-port 0" "--http-port 99999" "--http-port 443" "--release-url http://x" "--channel nightly" \
		"--version 1.2" "--public-url ftp://x" "--acme-email nope" "--bogus" "--version"; do
		# shellcheck disable=SC2086
		run main $args
		[ "$status" -eq 1 ]
	done
	[ ! -e "$T/var/log/install.log" ]
	load_script node.sh
	for args in "" "--panel https://p.example.com" "--panel http://p.example.com --token tok_0123456789abcdef" \
		"--panel https://p.example.com/path --token tok_0123456789abcdef" "--panel https://p.example.com --token short" \
		"--panel https://p.example.com --token tok_0123456789abcdef --fingerprint 12:34" \
		"--panel https://p.example.com --token tok_0123456789abcdef --servers-dir relative" \
		"--panel https://p.example.com --token tok_0123456789abcdef --servers-dir /a/../b" \
		"--panel https://p.example.com --token -rf"; do
		# shellcheck disable=SC2086
		run main $args
		[ "$status" -eq 1 ]
	done
}

# AC: SPEC-0012 AC-07
@test "Docker from snap is refused with the fix" {
	load_script node.sh
	: >"$T/snap/bin/docker"
	run check_docker_snap
	[ "$status" -eq 1 ]
	assert_contains "$output" "Docker from snap is not supported. Fix: sudo snap remove --purge docker"
	rm "$T/snap/bin/docker"
	write_stub snap <<'STUB'
[[ "$1 $2" == "list docker" ]]
STUB
	run check_docker_snap
	[ "$status" -eq 1 ]
	rm "$STUBS/snap"
	run check_docker_snap
	[ "$status" -eq 0 ]
}

# AC: SPEC-0012 AC-07
@test "a case-insensitive servers directory is refused; quotas are only recommended" {
	load_script node.sh
	mkdir -p "$T/var/lib/halvod"
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	run check_servers_dir
	[ "$status" -eq 0 ]
	assert_contains "$output" "Recommendation: $T/var/lib/halvod is on ext4 without project quotas"
	assert_contains "$output" "this script never formats a device"
	FS_TYPE=xfs FS_OPTIONS=rw,prjquota run check_servers_dir
	[ "$status" -eq 0 ]
	refute_contains "$output" "without project quotas"
	# A case-insensitive filesystem: "A" and "a" are the same file.
	write_stub mktemp <<'STUB'
d=$(/usr/bin/mktemp "$@")
ln -s a "$d/A"
echo "$d"
STUB
	run check_servers_dir
	[ "$status" -eq 1 ]
	assert_contains "$output" "case-insensitive filesystem"
	[ -z "$(find "$T/var/lib/halvod" -name '.halvo-case.*')" ]
}
