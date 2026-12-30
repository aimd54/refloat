#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Downloads the pinned borg build into .tools/, never as a system install.
# This is borg's self-contained Linux build (the single-directory
# variant, which starts faster than the self-extracting single file),
# built by borg's own release workflow against glibc 2.35. Checksums are
# pinned per version; bump BORG_VERSION in the Makefile, the Dockerfile
# and the table below together, on purpose, never implicitly.
set -eu

VERSION="${1:-1.4.5}"

case "$(uname -s)" in
    Linux) OS=linux ;;
    *) echo "get-borg.sh supports linux only; install borg yourself and set its path in settings" >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64) ARCH=x86_64 ;;
    aarch64 | arm64) ARCH=arm64 ;;
    *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

case "${VERSION}_${OS}_${ARCH}" in
    1.4.5_linux_x86_64) SUM=6f8de476db2d6123e887c5ebf8b29e2f5d3f4d67d7ef64acbe5c700d9aef13de ;;
    1.4.5_linux_arm64) SUM=579d977d4eafd5761aee51e4a5bd3c52a5533a4391393d465324f675d14d3bd9 ;;
    *) echo "no pinned checksum for borg ${VERSION} ${OS}/${ARCH}" >&2; exit 1 ;;
esac

FILE="borg-${OS}-glibc235-${ARCH}-gh.tgz"
URL="https://github.com/borgbackup/borg/releases/download/${VERSION}/${FILE}"

mkdir -p .tools
if [ -x .tools/borg ] && .tools/borg --version 2>/dev/null | grep -q "borg ${VERSION}$"; then
    echo ".tools/borg ${VERSION} already present"
    exit 0
fi

echo "downloading ${URL}"
curl -sSL -o ".tools/${FILE}" "${URL}"
echo "${SUM}  .tools/${FILE}" | sha256sum -c -
rm -rf .tools/borg-dir .tools/borg
tar -xzf ".tools/${FILE}" -C .tools
rm ".tools/${FILE}"
ln -s borg-dir/borg.exe .tools/borg
.tools/borg --version
