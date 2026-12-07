#!/usr/bin/env bats
# Release downloads through the download host's redirects (ADR-0041,
# TASK-0326): get.halvo.dev answers with a redirect to the GitHub Release
# asset; the installers follow at most three https redirects to the GitHub
# hosts only, and the signatures stay the trust root.

load helpers

setup() {
	require_container
	setup_root
	make_key
	load_script install.sh
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	LOG_FILE="$T/var/log/install.log"
	: >"$LOG_FILE"
	OS_ID=ubuntu OS_CODENAME=noble ARCH=amd64
	export RELEASE_ASSET_BASES="https://objects.githubusercontent.com"
}

# redirect_all TARGET... makes every file of the release host answer with a
# chain of redirects: the release URL to the first target, each target to
# the next, the last target to the asset host.
redirect_all() {
	local f rel from to
	while IFS= read -r f; do
		rel=${f#"$T/release/"}
		from="$RELEASE_BASE/$rel"
		for to in "$@"; do
			mkdir -p "$(dirname "$T/redirect/${from#https://}")"
			printf '%s/%s' "$to" "$rel" >"$T/redirect/${from#https://}"
			from="$to/$rel"
		done
		mkdir -p "$(dirname "$T/redirect/${from#https://}")"
		printf '%s/%s' "https://objects.githubusercontent.com" "$rel" >"$T/redirect/${from#https://}"
	done < <(find "$T/release" -type f)
}

# Task: TASK-0326 AC-02
@test "redirect_allowed accepts only https to the GitHub release hosts" {
	local u
	for u in https://github.com/halvo-dev/halvo/releases/download/v1.2.3/manifest.json \
		https://objects.githubusercontent.com/a/b https://release-assets.githubusercontent.com/x \
		https://GitHub.com/x https://github.com:443/x https://github.com; do
		redirect_allowed "$u" || fail "refused $u"
	done
	for u in http://github.com/x https://evil.example/x https://github.com.evil.example/x \
		https://github.com@evil.example/x https://user@github.com/x https://github.com:8443/x \
		https://raw.githubusercontent.com/x ftp://github.com/x 'https://github.com/a b' "" \
		https://get.halvo.dev/releases/1.2.3/x; do
		run redirect_allowed "$u"
		[ "$status" -ne 0 ] || fail "accepted $u"
	done
}

# Task: TASK-0326 AC-05
@test "release_resolve installs through one redirect hop to the asset host" {
	make_release 1.2.3
	redirect_all
	release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$REL_VERSION" = 1.2.3 ]
	grep -q '^package=halvo$' "$REL_DEB"
	grep -q '^https://objects.githubusercontent.com/releases/1.2.3/manifest.json$' "$T/curl-urls.log"
	grep -q '^https://objects.githubusercontent.com/channels/stable.json.sigs$' "$T/curl-urls.log"
}

# Task: TASK-0326 AC-02
@test "at most three redirects are followed" {
	make_release 1.2.3
	redirect_all https://github.com/a https://github.com/b
	release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$REL_VERSION" = 1.2.3 ]
	rm -rf "$T/redirect" "$WORK"/*
	: >"$T/curl-urls.log"
	redirect_all https://github.com/a https://github.com/b https://github.com/c
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -ne 0 ]
	grep -q 'more than 3 redirects' "$LOG_FILE"
	run grep -c 'objects.githubusercontent.com' "$T/curl-urls.log"
	[ "$output" = 0 ]
}

# Task: TASK-0326 AC-05
@test "a redirect to a host that is not a release host or to http is refused" {
	make_release 1.2.3
	local target
	for target in https://evil.example http://github.com https://github.com.evil.example; do
		rm -rf "$T/redirect" "$WORK"/*
		: >"$T/curl-urls.log"
		: >"$LOG_FILE"
		redirect_all "$target"
		run release_resolve "$RELEASE_BASE" stable "" halvo
		[ "$status" -ne 0 ] || fail "followed $target"
		grep -q 'refused a redirect' "$LOG_FILE" || fail "$target: $(cat "$LOG_FILE")"
		run grep -c "^$target" "$T/curl-urls.log"
		[ "$output" = 0 ] || fail "fetched $target"
	done
}
