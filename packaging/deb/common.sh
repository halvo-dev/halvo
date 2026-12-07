# Shared helpers of the Halvo maintainer scripts (TASK-0113). The release
# tool inlines this file into each script at build time, so the installed
# scripts are self-contained.

# halvo_parent_safe PATH succeeds when the parent of PATH is a root-owned
# directory that neither others nor the panel user can write, so nobody but
# root can rename or replace PATH between halvo_dir's checks and its chown
# and chmod (review re-check N1). The panel user's write access is tested
# as that user, which covers its groups and ACLs.
halvo_parent_safe() {
	parent=$(dirname -- "$1")
	[ "$(stat -L -c %u -- "$parent")" = 0 ] || return 1
	[ $((0$(stat -L -c %a -- "$parent") & 02)) -eq 0 ] || return 1
	if getent passwd halvo >/dev/null 2>&1 &&
		setpriv --reuid=halvo --regid=halvo --init-groups -- test -w "$parent" 2>/dev/null; then
		return 1
	fi
	return 0
}

# halvo_dir PATH MODE OWNER GROUP creates a directory the package owns, or
# fixes its mode and owner. It refuses (and fails the script) when the
# parent is not safe (halvo_parent_safe), so the checks below cannot be
# raced; a symlink or another file type at PATH is refused, never followed.
halvo_dir() {
	if ! halvo_parent_safe "$1"; then
		echo "halvo: refusing $1: its parent directory is not root's alone" >&2
		exit 1
	fi
	if [ -L "$1" ]; then
		echo "halvo: refusing the symbolic link $1" >&2
		exit 1
	fi
	if [ -e "$1" ] && [ ! -d "$1" ]; then
		echo "halvo: refusing $1: not a directory" >&2
		exit 1
	fi
	if [ ! -d "$1" ]; then
		mkdir -m "$2" -- "$1"
	fi
	chown -- "$3:$4" "$1"
	chmod -- "$2" "$1"
}

# halvo_once SOURCE TARGET MODE OWNER GROUP installs TARGET from SOURCE only
# if TARGET does not exist (SPEC-0012 D42: operator configuration is never
# overwritten). The copy is linked into place, which fails if TARGET appeared
# in the meantime, so an existing file is never replaced.
halvo_once() {
	if [ -e "$2" ] || [ -L "$2" ]; then
		return 0
	fi
	tmp="$2.dpkg-halvo.$$"
	rm -f -- "$tmp"
	install -m "$3" -o "$4" -g "$5" -- "$1" "$tmp"
	sync -- "$tmp"
	# ln fails if TARGET appeared meanwhile (kept) or on a real error (the
	# check below refuses that instead of hiding it).
	ln -- "$tmp" "$2" 2>/dev/null || true
	rm -f -- "$tmp"
	if [ ! -e "$2" ]; then
		echo "halvo: could not create $2" >&2
		exit 1
	fi
}

# halvo_root_dir PATH [MODE] ensures the root-owned top directory PATH (MODE,
# default 0755). A symbolic link is accepted only if it and its target
# directory are owned by root (an operator who moved the data to another
# disk); the target is never changed.
halvo_root_dir() {
	if [ -L "$1" ]; then
		target="$(readlink -f -- "$1")"
		if [ "$(stat -c %u -- "$1")" != 0 ] || [ ! -d "$target" ] || [ "$(stat -c %u -- "$target")" != 0 ]; then
			echo "halvo: $1 is a symbolic link that is not root's to a root-owned directory" >&2
			exit 1
		fi
		return 0
	fi
	halvo_dir "$1" "${2:-0755}" root root
}

# halvo_systemd reports whether systemd manages this system (not in a
# container build or chroot).
halvo_systemd() {
	[ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1
}
