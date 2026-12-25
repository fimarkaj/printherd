#!/usr/bin/env bash
# Writes the install.sh of a release: deploy/install.sh with the version and
# the checksums of the two packages filled in. It then checks the result.
# The release workflow and CI use it.
#
#   deploy/fill-installer.sh VERSION PACKAGE-DIR OUTPUT
set -euo pipefail

main() {
  [ $# = 3 ] || {
    echo "usage: $0 VERSION PACKAGE-DIR OUTPUT" >&2
    exit 2
  }
  local version=$1 dir=$2 out=$3 here arm64 amd64 sum name
  [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || {
    echo "Not a version like v0.1.0 or v0.1.0-rc.1: $version" >&2
    exit 1
  }
  here=$(dirname "$0")
  arm64=$(sha256sum "$dir/printherd_${version}_linux_arm64.tar.gz" | awk '{ print $1 }')
  amd64=$(sha256sum "$dir/printherd_${version}_linux_amd64.tar.gz" | awk '{ print $1 }')

  sed -e "s/^  VERSION=\"__VERSION__\"\$/  VERSION=\"$version\"/" \
    -e "s/^  SHA256_ARM64=\"__SHA256_ARM64__\"\$/  SHA256_ARM64=\"$arm64\"/" \
    -e "s/^  SHA256_AMD64=\"__SHA256_AMD64__\"\$/  SHA256_AMD64=\"$amd64\"/" \
    "$here/install.sh" >"$out"

  if grep -E '__(VERSION|SHA256_ARM64|SHA256_AMD64)__' "$out" >&2; then
    echo "A placeholder is left in $out" >&2
    exit 1
  fi
  bash -n "$out"
  for name in arm64 amd64; do
    sum=$(sha256sum "$dir/printherd_${version}_linux_${name}.tar.gz" | awk '{ print $1 }')
    grep -qx "  SHA256_${name^^}=\"$sum\"" "$out" || {
      echo "The $name checksum in $out does not match the package" >&2
      exit 1
    }
  done
  grep -qx "  VERSION=\"$version\"" "$out" || {
    echo "The version is not in $out" >&2
    exit 1
  }
}

main "$@"
