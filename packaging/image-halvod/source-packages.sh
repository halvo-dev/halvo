#!/bin/sh
# Prints source-packages.txt for both images: the files of the Debian source
# package of every package in packages.txt and in the distroless base, and of
# those in packages.txt of the panel image whose source is not in
# permissive-sources.txt, from the snapshot that the Dockerfile names
# (docs/release.md, "Re-pinning the image bases"). apt checks the signatures of the archive, so the SHA-256
# of every file comes from Debian. Needs Docker.
#
#   packaging/image-halvod/source-packages.sh > /tmp/source-packages.txt
set -eu
cd "$(dirname "$0")"
arg() { sed -n "s/^ARG $1=//p" Dockerfile; }
day=$(sed -n 's/.* day=\([0-9TZ]*\);.*/\1/p' Dockerfile)
base=$(docker create "$(arg BASE_IMAGE)" none)
list=$(mktemp)
trap 'docker rm "$base" >/dev/null; rm -f "$list"' EXIT
{
	cut -d' ' -f3,4 packages.txt
	awk 'NR == FNR { skip[$1] = 1; next } !($3 in skip) { print $3, $4 }' ../image/permissive-sources.txt ../image/packages.txt
	docker cp "$base:/var/lib/dpkg/status.d" - | tar -xO --exclude '*.md5sums' -f - | awk '
		function out() { if (package) print (name ? name : package), (source ? source : version) }
		/^Package: / { out(); package = $2; name = source = "" }
		/^Version: / { version = $2 }
		/^Source: / { name = $2; source = substr($3, 2, length($3) - 2) }
		END { out() }
	'
} | sort -u | docker run --rm --interactive --env "day=$day" "$(arg DEBIAN_IMAGE)" sh -euc '
	cat > /tmp/sources
	rm -f /etc/apt/sources.list.d/*
	archive=http://snapshot.debian.org/archive
	for suite in "debian/$day trixie" "debian/$day trixie-updates" "debian-security/$day trixie-security"; do
		echo "deb-src [signed-by=/usr/share/keyrings/debian-archive-keyring.pgp check-valid-until=no] $archive/$suite main"
	done > /etc/apt/sources.list
	apt-get -qq -o Acquire::Retries=5 update
	while read -r name version; do
		apt-get -qq --print-uris --only-source source "$name=$version" > /tmp/uris
		test -s /tmp/uris
		sed "s|^.$archive/\(.*\). \([^ ]*\) \([0-9]*\) SHA256:\(.*\)\$|$name $version \3 \4 \1|; s|%2b|+|g; s|%7e|~|g" /tmp/uris
	done < /tmp/sources
' > "$list"
LC_ALL=C sort "$list"
