#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Downloads the pinned kopia binary into .tools/, never as a system install.
# Checksums are pinned per version (they match the release's
# checksums.txt); bump KOPIA_VERSION in the Makefile, the Dockerfile and
# the table below together, on purpose, never implicitly.
set -eu

VERSION="${1:-0.23.1}"

case "$(uname -s)" in
    Linux) OS=linux ;;
    *) echo "get-kopia.sh supports linux only; install kopia yourself and set its path in settings" >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64) ARCH=x64 ;;
    aarch64 | arm64) ARCH=arm64 ;;
    *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

case "${VERSION}_${OS}_${ARCH}" in
    0.23.1_linux_x64) SUM=416d0f84a3dbb321a8b2d8f0997b1a0a6e915babe79ee76fa6e4d2bd1e1c5178 ;;
    0.23.1_linux_arm64) SUM=a4ffbc019e0b0f932e2632054e73ec521dc1e80172a00095369c53ecf4e5a6cb ;;
    *) echo "no pinned checksum for kopia ${VERSION} ${OS}/${ARCH}" >&2; exit 1 ;;
esac

NAME="kopia-${VERSION}-${OS}-${ARCH}"
URL="https://github.com/kopia/kopia/releases/download/v${VERSION}/${NAME}.tar.gz"

mkdir -p .tools
if [ -x .tools/kopia ] && .tools/kopia --version 2>/dev/null | grep -q "^${VERSION} "; then
    echo ".tools/kopia ${VERSION} already present"
    exit 0
fi

echo "downloading ${URL}"
curl -sSL -o ".tools/${NAME}.tar.gz" "${URL}"
echo "${SUM}  .tools/${NAME}.tar.gz" | sha256sum -c -
tar -xzf ".tools/${NAME}.tar.gz" -C .tools "${NAME}/kopia"
mv ".tools/${NAME}/kopia" .tools/kopia
rmdir ".tools/${NAME}"
rm ".tools/${NAME}.tar.gz"
chmod +x .tools/kopia
.tools/kopia --version
