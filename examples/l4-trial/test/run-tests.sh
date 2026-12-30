#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Runs every test/*_test.sh. Needs sh and jq; no Docker, no restic.
set -u
dir=$(cd "$(dirname "$0")" && pwd)
status=0
for t in "$dir"/*_test.sh; do
	printf '# %s\n' "$(basename "$t")"
	sh "$t" || status=1
done
exit "$status"
