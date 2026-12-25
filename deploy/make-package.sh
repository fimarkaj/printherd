#!/usr/bin/env bash
# Builds one release package, OUTDIR/printherd_VERSION_linux_ARCH.tar.gz.
# The release workflow and CI use it. Run it from the repository root.
#
#   deploy/make-package.sh VERSION ARCH OUTDIR
set -euo pipefail

main() {
  [ $# = 3 ] || {
    echo "usage: $0 VERSION ARCH OUTDIR" >&2
    exit 2
  }
  local version=$1 arch=$2 out=$3 name tmp
  name="printherd_${version}_linux_${arch}"
  tmp=$(mktemp -d)
  mkdir -p "$tmp/$name/deploy" "$out"
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$tmp/$name/printherd" ./cmd/printherd
  cp LICENSE THIRD_PARTY_NOTICES.md "$tmp/$name/"
  # What a person needs on the Pi. install.sh in here has no checksums (it
  # cannot hold its own package's); use it with --from.
  cp deploy/install.sh deploy/70-printherd.rules deploy/printherd.service \
    deploy/printherd-share.conf deploy/journald-printherd.conf "$tmp/$name/deploy/"
  tar -C "$tmp" --sort=name --owner=0 --group=0 --numeric-owner -czf "$out/$name.tar.gz" "$name"
  rm -rf "$tmp"
}

main "$@"
