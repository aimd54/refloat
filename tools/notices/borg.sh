#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Prints the licence texts of borg's self-contained build: borg, the
# Python runtime and packages frozen into it, and the Ubuntu 22.04
# libraries beside them. Needs Docker and network access. It fails when
# the unpacked build in .tools holds a library it does not know.
set -eu

BORG_VERSION="${1:?usage: borg.sh BORG_VERSION}"
PYTHON_VERSION=3.11.15
PYINSTALLER_VERSION=6.14.2
INTERNAL=.tools/borg-dir/_internal

for lib in "$INTERNAL"/*.so*; do
    case "$(basename "$lib")" in
        libacl.so.1 | libbz2.so.1.0 | libcrypto.so.3 | libffi.so.8 | libfuse3.so.3 | \
        liblz4.so.1 | liblzma.so.5 | libpython3.11.so.1.0 | libreadline.so.8 | libssl.so.3 | \
        libtinfo.so.6 | libuuid.so.1 | libxxhash.so.0 | libz.so.1 | libzstd.so.1) ;;
        *) echo "borg.sh: unknown library $lib: add its licence below" >&2; exit 1 ;;
    esac
done

docker run --rm -i -e LC_ALL=C.UTF-8 -e BORG="$BORG_VERSION" -e PYTHON="$PYTHON_VERSION" \
    -e PYINSTALLER="$PYINSTALLER_VERSION" ubuntu:22.04 sh -eu <<'INNER'
exec 3>&1 1>&2
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -qq -y --no-install-recommends ca-certificates curl unzip python3-pip \
    libfuse3-3 libreadline8 >/dev/null

rule() { printf '\n========================================================================\n%s\n========================================================================\n\n' "$1" >&3; }
fetch() { rule "$1"; curl -fsSL "https://raw.githubusercontent.com/$2" >&3; }

cat >&3 <<EOF
The borg $BORG build shipped in the Refloat image: borg itself, the Python
runtime and packages it freezes, and the Ubuntu 22.04 libraries beside it.

Source: borg at https://github.com/borgbackup/borg, Python at
https://github.com/python/cpython, the Python packages at
https://pypi.org under the names below, and the libraries as Ubuntu 22.04
source packages at https://packages.ubuntu.com/source/jammy/ under the
names below.

The build does not record the versions of colorama, idna, iniconfig,
msgpack, outcome, packaging, pluggy, pyfuse3, pygments, sniffio,
sortedcontainers, trio and wheel. Their texts come from a current release.
EOF

fetch "borg $BORG" "borgbackup/borg/$BORG/LICENSE"
fetch "borg $BORG: authors and bundled code" "borgbackup/borg/$BORG/AUTHORS"
fetch "Python $PYTHON" "python/cpython/v$PYTHON/LICENSE"
fetch "Python $PYTHON: incorporated software" "python/cpython/v$PYTHON/Doc/license.rst"
fetch "PyInstaller $PYINSTALLER (bootloader)" "pyinstaller/pyinstaller/v$PYINSTALLER/COPYING.txt"
fetch "pyfuse3" "libfuse/pyfuse3/main/LICENSE"

mkdir /w && cd /w
pip download -q --no-deps --only-binary :all: --python-version 3.11 \
    attrs==26.1.0 setuptools==80.9.0 pytest==8.4.1 \
    colorama idna iniconfig msgpack outcome packaging pluggy pygments \
    sniffio sortedcontainers trio wheel
for whl in *.whl; do
    name="${whl%%-*}"
    unzip -q "$whl" -d "$name"
    found=$(find "$name" -type f \( -iname 'LICEN[CS]E*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) \
        ! -name '*.py' ! -name '*.pyc' | sort)
    [ -n "$found" ] || { echo "borg.sh: no licence text in $whl" >&2; exit 1; }
    for f in $found; do
        rule "$f"
        cat "$f" >&3
    done
done

for pkg in libacl1 libbz2-1.0 libffi8 libfuse3-3 liblz4-1 liblzma5 libreadline8 \
    libssl3 libtinfo6 libuuid1 libxxhash0 libzstd1 zlib1g; do
    rule "$pkg (Ubuntu 22.04)"
    cat "/usr/share/doc/$pkg/copyright" >&3
done
for name in GPL-2 GPL-3 LGPL-2 LGPL-2.1 Apache-2.0; do
    rule "$name, as referred to above"
    cat "/usr/share/common-licenses/$name" >&3
done
INNER
