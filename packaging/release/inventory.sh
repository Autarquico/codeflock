#!/bin/sh
# What the build job of release.yml hands to the sign-publish job, and the check that it arrived as built.
#
#   inventory.sh record DIST          writes DIST/SHA256SUMS for the four cflk_*.tar.gz and prints its digest
#   inventory.sh verify DIST DIGEST   DIST holds exactly those four tarballs and the SHA256SUMS with DIGEST,
#                                     and every tarball matches its line
#
# Exits 1 with a message on stderr when the inventory is wrong, 2 on bad usage.
set -eu

fail() { echo "inventory.sh: $*" >&2; exit 1; }
usage() { echo "usage: inventory.sh record DIST | verify DIST DIGEST" >&2; exit 2; }

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}

TARBALLS=4

[ $# -ge 2 ] || usage
cmd=$1
dist=$2
[ -d "$dist" ] || fail "$dist is not a directory"

case $cmd in
record)
	[ $# -eq 2 ] || usage
	: >"$dist/SHA256SUMS.tmp"
	for f in "$dist"/cflk_*.tar.gz; do
		[ -f "$f" ] || continue
		printf '%s  %s\n' "$(sha256_of "$f")" "${f##*/}" >>"$dist/SHA256SUMS.tmp"
	done
	mv "$dist/SHA256SUMS.tmp" "$dist/SHA256SUMS"
	n=$(wc -l <"$dist/SHA256SUMS" | tr -d ' ')
	[ "$n" -eq "$TARBALLS" ] || fail "$n tarballs, want $TARBALLS"
	sha256_of "$dist/SHA256SUMS"
	;;
verify)
	[ $# -eq 3 ] || usage
	want=$3
	[ -n "$want" ] || fail "no digest to compare with"
	[ -f "$dist/SHA256SUMS" ] || fail "no SHA256SUMS"
	[ "$(sha256_of "$dist/SHA256SUMS")" = "$want" ] || fail "SHA256SUMS is not the one the build recorded"
	n=$(wc -l <"$dist/SHA256SUMS" | tr -d ' ')
	[ "$n" -eq "$TARBALLS" ] || fail "SHA256SUMS lists $n files, want $TARBALLS"
	while read -r sum name; do
		case $name in cflk_*.tar.gz) ;; *) fail "SHA256SUMS lists $name" ;; esac
		[ ! -L "$dist/$name" ] || fail "$name is a symlink"
		[ -f "$dist/$name" ] || fail "$name is missing"
		[ "$(sha256_of "$dist/$name")" = "$sum" ] || fail "$name does not match SHA256SUMS"
	done <"$dist/SHA256SUMS"
	listed=$(awk '{print $2}' "$dist/SHA256SUMS" | sort)
	present=$(cd "$dist" && find . -mindepth 1 ! -name SHA256SUMS | sed 's|^\./||' | sort)
	[ "$present" = "$listed" ] || fail "DIST holds other files than SHA256SUMS lists: $(echo "$present" | tr '\n' ' ')"
	;;
*)
	usage
	;;
esac
