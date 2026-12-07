#!/usr/bin/env bats
# TASK-0193 AC-02, AC-03: execute the exact documented verification command
# with real minisign and a throwaway key, before any script execution.

load helpers

setup() {
	require_container
	if ! command -v minisign >/dev/null 2>&1; then
		DEBIAN_FRONTEND=noninteractive apt-get install -y -qq minisign >/dev/null
	fi
	cd "$BATS_TEST_TMPDIR"
	minisign -G -W -p test.pub -s test.key >/dev/null
	HALVO_RELEASE_KEY="$(tail -n 1 test.pub)"
	export HALVO_RELEASE_KEY
}

documented_command() {
	awk '/^minisign -Vm / { sub(/ &&$/, ""); print; exit }' "$1"
}

@test "both guides use the same working minisign verification command" {
	local command other script verify
	command="$(documented_command "$REPO_ROOT/deploy/install/README.md")"
	other="$(documented_command "$REPO_ROOT/docs/operator/install.md")"
	[ -n "$command" ]
	[ "$command" = "$other" ]
	for script in install.sh node.sh; do
		printf '#!/bin/bash\nprintf executed > ran\n# %s\n' "$script" >"$script"
		minisign -Sm "$script" -s test.key -t "halvo test $script" >/dev/null
		verify="${command//install.sh/$script}"
		run bash -c "$verify"
		[ "$status" -eq 0 ]
		[ ! -e ran ]
		# A changed script, a changed trusted comment and
		# a different public key must all stop the execution chain.
		cp "$script.minisig" good.minisig
		printf '# changed\n' >>"$script"
		run bash -c "$verify && bash $script"
		[ "$status" -ne 0 ]
		[ ! -e ran ]
		sed -i '$d' "$script"
		sed 's/trusted comment: halvo test/trusted comment: halvo evil/' good.minisig >"$script.minisig"
		run bash -c "$verify && bash $script"
		[ "$status" -ne 0 ]
		[ ! -e ran ]
		cp good.minisig "$script.minisig"
		minisign -G -W -p other.pub -s other.key >/dev/null
		run env HALVO_RELEASE_KEY="$(tail -n 1 other.pub)" bash -c "$verify && bash $script"
		[ "$status" -ne 0 ]
		[ ! -e ran ]
		# Avoid minisign's interactive overwrite question on the second loop.
		rm other.pub other.key
	done
}
