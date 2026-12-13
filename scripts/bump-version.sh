#!/bin/sh
# Set the release version everywhere it appears, adding changelog entries.
#   scripts/bump-version.sh 0.4.0 "Short description of the release"
# Review the diff, edit the changelog text if needed, then commit on develop.
set -eu
cd "$(dirname "$0")/.."

if [ $# -lt 1 ]; then
	echo "usage: $0 X.Y.Z [summary]" >&2
	exit 2
fi
v=${1#v}
summary=${2:-New upstream release.}
if ! printf '%s\n' "$v" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
	echo "version must look like 1.2.3, got '$v'" >&2
	exit 2
fi

# Changelogs are public, so use the packaging maintainer, not the git identity.
maintainer=$(sed -n 's/^Maintainer: *//p' packaging/debian/control)
name=${MAINTAINER_NAME:-${maintainer% <*}}
email=$(printf '%s\n' "$maintainer" | sed 's/.*<\(.*\)>.*/\1/')
email=${MAINTAINER_EMAIL:-$email}

sed -i "s/^VERSION *?= .*/VERSION  ?= $v/" Makefile
sed -i "s/^Version: .*/Version:        $v/" packaging/rpm/amdgpu-exporter.spec
sed -i "s/^pkgver=.*/pkgver=$v/; s/^pkgrel=.*/pkgrel=1/" packaging/arch/PKGBUILD
sed -i "s/^\tpkgver = .*/\tpkgver = $v/; s/^\tpkgrel = .*/\tpkgrel = 1/; s|amd-collector-[0-9.]*\.tar\.gz::\(.*\)/v[0-9.]*\.tar\.gz|amd-collector-$v.tar.gz::\1/v$v.tar.gz|" packaging/arch/.SRCINFO
sed -i "s/^\.TH AMDGPU_EXPORTER 1 \"[^\"]*\" \"amdgpu_exporter [^\"]*\"/.TH AMDGPU_EXPORTER 1 \"$(date +%Y-%m-%d)\" \"amdgpu_exporter $v\"/" man/amdgpu_exporter.1

# RPM %changelog: newest entry first, right after the %changelog line.
rpm_date=$(LC_ALL=C date '+%a %b %d %Y')
sed -i "/^%changelog/a * $rpm_date $name <$email> - $v-1\n- $summary\n" packaging/rpm/amdgpu-exporter.spec

# Debian changelog: prepend an entry (RFC 2822 date, two spaces before it).
tmp=$(mktemp)
{
	printf 'amdgpu-exporter (%s-1) unstable; urgency=medium\n\n  * %s\n\n -- %s <%s>  %s\n\n' \
		"$v" "$summary" "$name" "$email" "$(LC_ALL=C date -R)"
	cat packaging/debian/changelog
} >"$tmp"
# Copy the contents: mv would also carry over mktemp's 0600 mode.
cat "$tmp" >packaging/debian/changelog
rm -f "$tmp"

scripts/check-version.sh "$v"
