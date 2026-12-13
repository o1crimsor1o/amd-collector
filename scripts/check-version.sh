#!/bin/sh
# Check that every file carrying the release version agrees.
#   scripts/check-version.sh            all files must match the Makefile
#   scripts/check-version.sh 0.3.0      all files must be 0.3.0 (release: tag v0.3.0)
set -eu
cd "$(dirname "$0")/.."

make_v=$(sed -n 's/^VERSION *?= *//p' Makefile)
want=${1:-$make_v}
case $want in
	v*) want=${want#v} ;;
esac

fail=0
check() { # file, found
	if [ "$2" != "$want" ]; then
		echo "version mismatch: $1 has '$2', want '$want'" >&2
		fail=1
	fi
}

check Makefile "$make_v"
check packaging/rpm/amdgpu-exporter.spec "$(sed -n 's/^Version: *//p' packaging/rpm/amdgpu-exporter.spec)"
check "packaging/rpm/amdgpu-exporter.spec %changelog" \
	"$(sed -n '/^%changelog/{n;s/.* - \([^-]*\)-[0-9]*$/\1/p;q}' packaging/rpm/amdgpu-exporter.spec)"
check packaging/arch/PKGBUILD "$(sed -n 's/^pkgver=//p' packaging/arch/PKGBUILD)"
check packaging/arch/.SRCINFO "$(sed -n 's/^\tpkgver = //p' packaging/arch/.SRCINFO)"
check packaging/debian/changelog "$(sed -n '1s/^[^(]*(\([^-)]*\)-[^)]*).*/\1/p' packaging/debian/changelog)"
check man/amdgpu_exporter.1 "$(sed -n 's/^\.TH .*"amdgpu_exporter \([^"]*\)".*/\1/p' man/amdgpu_exporter.1)"

if [ "$fail" -ne 0 ]; then
	echo "fix with: scripts/bump-version.sh $want" >&2
	exit 1
fi
echo "version $want consistent"
