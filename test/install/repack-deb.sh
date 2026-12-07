#!/usr/bin/env bash
# Repackages a release .deb of tools/release with the fresh-VM test build of
# its binary (SPEC-0012 D25, D32; TASK-0119). Test artifacts only: the
# binary carries the run's throwaway key (-tags halvo_testkeys) and the
# package is signed with that key, never with a release key.
#
#   repack-deb.sh SKELETON.deb BINARY VERSION OUT.deb [broken]
#
# SKELETON.deb is the package `release build` made (maintainer scripts,
# units, configuration templates, backup executables); BINARY replaces
# usr/bin/<package>, VERSION the control file's Version. With "broken" the
# package is the rollback fixture of the run: usr/bin/halvo refuses `serve`
# (the panel never becomes healthy, D11, D12) and usr/bin/halvod refuses
# `run` and `doctor` (the daemon never passes doctor --quick, D16, D34);
# every other subcommand runs the real binary, so migrations and the
# version report behave as in a real release.
#
# Needs dpkg-deb (fresh-vm.sh runs it in a pinned Ubuntu container where
# the host has none). The output is reproducible: every file gets the
# skeleton's SOURCE_DATE_EPOCH (or 0), so two hosts with the same image
# build byte-identical packages.
set -euo pipefail

main() {
	(($# == 4 || $# == 5)) || {
		echo "usage: repack-deb.sh SKELETON.deb BINARY VERSION OUT.deb [broken]" >&2
		exit 2
	}
	local skel=$1 bin=$2 version=$3 out=$4 broken=${5:-} pkg real
	[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
		echo "repack-deb.sh: version $version is not MAJOR.MINOR.PATCH" >&2
		exit 2
	}
	[[ -z "$broken" || "$broken" == broken ]] || {
		echo "repack-deb.sh: the fifth argument must be \"broken\"" >&2
		exit 2
	}
	WORKDIR=$(mktemp -d)
	trap 'rm -rf -- "$WORKDIR"' EXIT
	local work=$WORKDIR
	dpkg-deb -R -- "$skel" "$work/root"
	pkg=$(sed -n 's/^Package: //p' "$work/root/DEBIAN/control")
	[[ "$pkg" == halvo || "$pkg" == halvod ]] || {
		echo "repack-deb.sh: unexpected package $pkg" >&2
		exit 1
	}
	sed -i "s/^Version: .*/Version: $version/" "$work/root/DEBIAN/control"
	if [[ -z "$broken" ]]; then
		install -m 0755 -- "$bin" "$work/root/usr/bin/$pkg"
	else
		real="usr/lib/halvo/fresh-vm-real-$pkg"
		install -m 0755 -- "$bin" "$work/root/$real"
		broken_wrapper "$pkg" "/$real" >"$work/root/usr/bin/$pkg"
		chmod 0755 "$work/root/usr/bin/$pkg"
	fi
	(
		cd "$work/root"
		find . -path ./DEBIAN -prune -o -type f -print | LC_ALL=C sort | sed 's#^\./##' |
			while IFS= read -r f; do md5sum -- "$f"; done
	) >"$work/root/DEBIAN/md5sums"
	# Installed-Size follows the swapped-in binary (KiB, as dpkg counts it).
	local kib
	kib=$(du -s -k --apparent-size --exclude=DEBIAN -- "$work/root" | cut -f1)
	sed -i "s/^Installed-Size: .*/Installed-Size: $kib/" "$work/root/DEBIAN/control"
	export SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH:-0}
	find "$work/root" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
	dpkg-deb --root-owner-group -Zgzip -z6 -b -- "$work/root" "$out" >/dev/null
}

broken_wrapper() {
	local refuse
	case $1 in
	halvo) refuse="serve" ;;
	halvod) refuse="run|doctor" ;;
	esac
	cat <<EOF
#!/bin/sh
# Fresh-VM rollback fixture (TASK-0119), never a real release.
case "\${1:-}" in
$refuse)
	echo "fresh-vm broken test release: $1 \$1 refuses to run" >&2
	exit 1
	;;
esac
exec $2 "\$@"
EOF
}

main "$@"
