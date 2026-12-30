#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Downloads the pinned restic binary into .tools/, never as a system install.
# Checksums are pinned per version; bump RESTIC_VERSION in the Makefile and
# extend the table below together, on purpose, never implicitly.
set -eu

VERSION="${1:-0.19.1}"

case "$(uname -s)" in
    Linux) OS=linux ;;
    *) echo "get-restic.sh supports linux only; install restic yourself and set restic.path in settings" >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64) ARCH=amd64 ;;
    aarch64 | arm64) ARCH=arm64 ;;
    *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

case "${VERSION}_${OS}_${ARCH}" in
    0.19.1_linux_amd64) SUM=f415415624dcc452f2a02b8c33641791a8c6d6d3b65bbb3543fcf9a25151585c ;;
    0.19.1_linux_arm64) SUM=a5f64aaab53d51e311fa3829124c5b703f2d14cf187d8640b6be3b2b49376465 ;;
    *) echo "no pinned checksum for restic ${VERSION} ${OS}/${ARCH}" >&2; exit 1 ;;
esac

FILE="restic_${VERSION}_${OS}_${ARCH}.bz2"
URL="https://github.com/restic/restic/releases/download/v${VERSION}/${FILE}"

mkdir -p .tools
if [ -x .tools/restic ] && .tools/restic version 2>/dev/null | grep -q "restic ${VERSION}"; then
    echo ".tools/restic ${VERSION} already present"
    exit 0
fi

echo "downloading ${URL}"
curl -sSL -o ".tools/${FILE}" "${URL}"
echo "${SUM}  .tools/${FILE}" | sha256sum -c -
bunzip2 -f ".tools/${FILE}"
mv ".tools/restic_${VERSION}_${OS}_${ARCH}" .tools/restic
chmod +x .tools/restic
.tools/restic version
