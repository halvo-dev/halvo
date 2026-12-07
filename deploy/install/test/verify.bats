#!/usr/bin/env bats
# Release verification of the installers (SPEC-0012 D1–D3, D31, D38(8),
# D48; AC-07): minisign signatures checked with OpenSSL, the JSON reader,
# and the index/manifest/package chain.

load helpers

setup() {
	require_container
	setup_root
	make_key
	load_script install.sh
	# make_work_dir would replace bats' own EXIT trap.
	WORK="$BATS_TEST_TMPDIR/work"
	mkdir -p "$WORK"
	LOG_FILE="$T/var/log/install.log"
	: >"$LOG_FILE"
	OS_ID=ubuntu OS_CODENAME=noble ARCH=amd64
}

# AC: SPEC-0012 AC-07
@test "a Go-generated minisign vector verifies, and any change refuses it" {
	local v="$BATS_TEST_DIRNAME/fixtures/go-vector"
	HALVO_RELEASE_KEYS=("$(cat "$v/key.pub")")
	minisign_verify "$v/stable.json" "$v/stable.json.sigs"
	minisign_verify "$v/manifest.json" "$v/manifest.json.sigs"
	cp "$v/stable.json" "$T/changed.json"
	printf ' ' >>"$T/changed.json"
	run minisign_verify "$T/changed.json" "$v/stable.json.sigs"
	[ "$status" -ne 0 ]
	# The signature of one file never verifies another.
	run minisign_verify "$v/manifest.json" "$v/stable.json.sigs"
	[ "$status" -ne 0 ]
	# A changed trusted comment breaks the global signature.
	sed 's/hashed /hashes /' "$v/stable.json.sigs" >"$T/tc.sigs"
	run minisign_verify "$v/stable.json" "$T/tc.sigs"
	[ "$status" -ne 0 ]
}

# AC: SPEC-0012 AC-07
@test "a signature by another key, a legacy Ed signature and empty key slots are refused" {
	echo '{"a": 1}' >"$T/doc.json"
	sign "$T/doc.json"
	minisign_verify "$T/doc.json" "$T/doc.json.sigs"
	# Another built-in key with the same key ID does not verify.
	local other
	other=$({
		printf 'Ed'
		cat "$BATS_TEST_TMPDIR/key/id"
		head -c 32 /dev/urandom
	} | base64 -w0)
	HALVO_RELEASE_KEYS=("$other")
	run minisign_verify "$T/doc.json" "$T/doc.json.sigs"
	[ "$status" -ne 0 ]
	HALVO_RELEASE_KEYS=("$(cat "$BATS_TEST_TMPDIR/key/pub")")
	sign "$T/doc.json" Ed
	run minisign_verify "$T/doc.json" "$T/doc.json.sigs"
	[ "$status" -ne 0 ]
	HALVO_RELEASE_KEYS=()
	run minisign_verify "$T/doc.json" "$T/doc.json.sigs"
	[ "$status" -eq 1 ]
	assert_contains "$output" "release_keys_missing"
}

# Task: TASK-0334 AC-02
# Task: TASK-0334 AC-03
@test "the shipped production key list refuses a document signed by any other key" {
	local line
	line=$(grep '^HALVO_RELEASE_KEYS=' "$INSTALL_DIR/install.sh")
	[[ "$line" =~ ^HALVO_RELEASE_KEYS=\(\"([A-Za-z0-9+/=]+)\"\)$ ]] || fail "$line"
	HALVO_RELEASE_KEYS=("${BASH_REMATCH[1]}")
	b64_decode "${HALVO_RELEASE_KEYS[0]}" "$T/prod.pub" 42
	[ "$(head -c 2 "$T/prod.pub")" = Ed ]
	[ "$(reverse_hex "$(head -c 10 "$T/prod.pub" | tail -c 8 | hex_of)")" = fa2fb7405e648e08 ]
	printf '{"a":1}' >"$T/doc.json"
	sign "$T/doc.json" ED
	run minisign_verify "$T/doc.json" "$T/doc.json.sigs"
	[ "$status" -eq 1 ]
	refute_contains "$output" "release_keys_missing"
}

# AC: SPEC-0012 AC-07
@test "malformed signature documents are refused" {
	echo '{"a": 1}' >"$T/doc.json"
	sign "$T/doc.json"
	local bad
	for bad in '{}' '{"signatures": []}' '{"signatures": [{"alg": "minisign-ed25519", "key_id": "zz"}]}' \
		'{"signatures": [1], "signatures": [2]}' 'not json'; do
		printf '%s' "$bad" >"$T/bad.sigs"
		run minisign_verify "$T/doc.json" "$T/bad.sigs"
		[ "$status" -ne 0 ]
	done
	# A key_id that differs from the ID inside the signature.
	sed 's/"key_id": "[0-9A-F]*"/"key_id": "0000000000000000"/' "$T/doc.json.sigs" >"$T/bad.sigs"
	run minisign_verify "$T/doc.json" "$T/bad.sigs"
	[ "$status" -ne 0 ]
	# Oversized.
	head -c 20000 /dev/zero | tr '\0' ' ' >"$T/big.sigs"
	cat "$T/doc.json.sigs" >>"$T/big.sigs"
	run minisign_verify "$T/doc.json" "$T/big.sigs"
	[ "$status" -ne 0 ]
}

# AC: SPEC-0012 AC-07
@test "json_flat reads nested documents and refuses duplicates, garbage and control characters" {
	printf '{"a": {"b": [1, "x\\"y", true]}, "c": null}' >"$T/j.json"
	run json_flat "$T/j.json"
	[ "$status" -eq 0 ]
	assert_contains "$output" $'a.b.0\t1'
	assert_contains "$output" $'a.b.1\tx\\"y'
	assert_contains "$output" $'a.b.#\t3'
	assert_contains "$output" $'c\tnull'
	for bad in '{"a": 1, "a": 2}' '{"a": 1} x' '[1]' '{"a": "x' "{\"a\": \"x$(printf '\t')y\"}" '{"a" 1}' '{"a.b": 1}'; do
		printf '%s' "$bad" >"$T/j.json"
		run json_flat "$T/j.json"
		[ "$status" -ne 0 ]
	done
}

# AC: SPEC-0012 AC-07
@test "json_unescape resolves only the escapes of signed documents" {
	run json_unescape 'a\tb\u003c\u0026\u003e\"\\\/'
	[ "$status" -eq 0 ]
	[ "$output" = $'a\tb<&>"\\/' ]
	run json_unescape 'x\n'
	[ "$status" -ne 0 ]
	run json_unescape '\u00e9'
	[ "$status" -ne 0 ]
}

# AC: SPEC-0012 AC-07
@test "release_resolve installs only a package listed in a valid signed index and manifest" {
	make_release 1.2.3
	release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$REL_VERSION" = 1.2.3 ]
	grep -q '^package=halvo$' "$REL_DEB"
	grep -q '^codename=noble$' "$REL_DEB"
	grep -q '^arch=amd64$' "$REL_DEB"
	release_resolve "$RELEASE_BASE" stable 1.2.3 halvod
	grep -q '^package=halvod$' "$REL_DEB"
}

# AC: SPEC-0012 AC-07
@test "release_resolve picks the package of the distribution and architecture" {
	make_release 1.2.3
	OS_CODENAME=trixie ARCH=arm64
	release_resolve "$RELEASE_BASE" stable "" halvod
	grep -q '^codename=trixie$' "$REL_DEB"
	grep -q '^arch=arm64$' "$REL_DEB"
}

# AC: SPEC-0012 AC-07
@test "release_resolve refuses an expired, a future, an unsigned or a foreign index" {
	local now
	now=$(date -u +%s)
	REL_EXPIRES=$((now - 10)) make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "update information is outdated"

	rm -rf "$T/release"
	REL_ISSUED=$((now + 3 * 86400)) make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "dated in the future"

	rm -rf "$T/release"
	make_release 1.2.3
	sed -i 's/"latest": "1.2.3"/"latest": "1.2.4"/' "$T/release/channels/stable.json"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not verify"

	rm "$T/release/channels/stable.json.sigs"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "cannot download"

	rm -rf "$T/release"
	make_release 1.2.3 beta
	cp "$T/release/channels/beta.json" "$T/release/channels/stable.json"
	cp "$T/release/channels/beta.json.sigs" "$T/release/channels/stable.json.sigs"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "not the stable index"
}

# AC: SPEC-0012 AC-07
@test "release_resolve refuses a version outside the index, a swapped manifest and a wrong product" {
	make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable 1.2.4 halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "not listed in the stable channel"

	# A manifest that is signed but not the one the index lists.
	printf ' ' >>"$T/release/releases/1.2.3/manifest.json"
	sign "$T/release/releases/1.2.3/manifest.json"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not match the channel index"

	rm -rf "$T/release"
	REL_PRODUCT=other make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not describe Halvo 1.2.3"
}

# AC: SPEC-0012 AC-07
@test "release_resolve refuses an unsupported platform and a package that differs from the manifest" {
	make_release 1.2.3
	ARCH=riscv64
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "update_unsupported_platform"

	ARCH=amd64
	local deb="$T/release/releases/1.2.3/halvo_1.2.3_noble_amd64.deb"
	sed -i 's/^arch=amd64$/arch=AMD64/' "$deb"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not match its signed manifest; no Halvo, PostgreSQL or Docker package was installed"
	printf 'more\n' >>"$deb"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "larger than its signed manifest says"
}

# AC: SPEC-0012 AC-07
@test "--verify-sigstore checks the cosign bundle of the package and needs cosign" {
	make_release 1.2.3
	OPT_VERIFY_SIGSTORE=1
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "--verify-sigstore needs cosign"
	write_stub cosign <<'STUB'
exit "${COSIGN_RC:-0}"
STUB
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "cannot download $RELEASE_BASE/releases/1.2.3/halvo_1.2.3_noble_amd64.deb.sigstore.json"
	echo '{}' >"$T/release/releases/1.2.3/halvo_1.2.3_noble_amd64.deb.sigstore.json"
	release_resolve "$RELEASE_BASE" stable "" halvo
	grep -q -- "cosign verify-blob --bundle $WORK/bundle.sigstore.json --certificate-identity https://github.com/halvo-dev/halvo/.github/workflows/release.yml@refs/tags/v1.2.3 --certificate-oidc-issuer https://token.actions.githubusercontent.com -- $REL_DEB" "$STUBLOG"
	COSIGN_RC=1 run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "Sigstore provenance of halvo_1.2.3_noble_amd64.deb does not verify"
}

# AC: SPEC-0012 AC-07
@test "an index valid for more than 30 days or expiring before it was issued is refused" {
	local now
	now=$(date -u +%s)
	REL_ISSUED=$((now - 3600)) REL_EXPIRES=$((now + 40 * 86400)) make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "valid for more than 30 days"
}

# AC: SPEC-0012 AC-07
@test "a manifest of another channel than its index is refused" {
	REL_MANIFEST_CHANNEL=beta make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "does not describe Halvo 1.2.3 (stable)"
}

# AC: SPEC-0012 AC-07
@test "a release signed only by the second key slot verifies (rotation, D4)" {
	make_key "$BATS_TEST_TMPDIR/key2"
	SIGN_KEY="$BATS_TEST_TMPDIR/key2" make_release 1.2.3
	HALVO_RELEASE_KEYS=("$(cat "$BATS_TEST_TMPDIR/key/pub")")
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	HALVO_RELEASE_KEYS=("$(cat "$BATS_TEST_TMPDIR/key/pub")" "$(cat "$BATS_TEST_TMPDIR/key2/pub")")
	release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$REL_VERSION" = 1.2.3 ]
}

# AC: SPEC-0012 AC-07
@test "the index state only moves forward and is seeded on first use (D2, D38(8))" {
	make_release 1.2.3
	release_resolve "$RELEASE_BASE" stable "" halvo
	mkdir -p "$(dirname "$INDEX_STATE")"
	seed_index_state
	[ "$(stat -c '%a %U' "$INDEX_STATE")" = "600 root" ]
	json_flat "$INDEX_STATE" >"$T/state.flat"
	[ "$(json_get "$T/state.flat" schema)" = 1 ]
	[ "$(json_get "$T/state.flat" channels.stable.index_sha256)" = "$(sha256sum "$T/release/channels/stable.json" | cut -d' ' -f1)" ]
	[ "$(json_get "$T/state.flat" channels.stable.issued_at)" = "$(json_get "$WORK/index.flat" issued_at)" ]
	# A seeded state is never changed.
	local before
	before=$(sha256sum "$INDEX_STATE")
	seed_index_state
	[ "$before" = "$(sha256sum "$INDEX_STATE")" ]
	# An index older than the stored one is refused; a malformed state too.
	rm -rf "$T/release"
	REL_ISSUED=$(($(date -u +%s) - 7200)) make_release 1.2.3
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "older than the last accepted one"
	echo '{"schema":' >"$INDEX_STATE"
	run release_resolve "$RELEASE_BASE" stable "" halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "is malformed; the update state is not trusted"
}

# AC: SPEC-0012 AC-07
@test "the index expiry is checked again right before installing (D48(1))" {
	make_release 1.2.3
	release_resolve "$RELEASE_BASE" stable "" halvo
	REL_INDEX_EXPIRES=$(($(date -u +%s) - 1))
	run install_package halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "expired during the installation"
	[ ! -e "$T/dpkg/halvo" ]
}

# AC: SPEC-0012 AC-07
@test "prerelease versions compare as the package writes them (1.3.0-beta.1 is 1.3.0~beta.1)" {
	REL_VERSION=1.3.0-beta.1
	printf '1.3.0~beta.1' >"$T/dpkg/halvo"
	REL_INDEX_EXPIRES=$(($(date -u +%s) + 3600))
	run install_package halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "halvo 1.3.0~beta.1 is installed already"
	printf '1.3.0~beta.2' >"$T/dpkg/halvo"
	run refuse_downgrade halvo
	[ "$status" -eq 1 ]
	assert_contains "$output" "newer than 1.3.0-beta.1"
	printf '1.2.0' >"$T/dpkg/halvo"
	run refuse_downgrade halvo
	[ "$status" -eq 0 ]
}
