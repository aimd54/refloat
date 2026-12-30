# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# shellcheck shell=sh
# Tiny TAP-style assertions shared by the *_test.sh files.
T_N=0
T_FAILED=0

# check NAME EXPECTED ACTUAL
check() {
	T_N=$((T_N + 1))
	if [ "$2" = "$3" ]; then
		printf 'ok %d - %s\n' "$T_N" "$1"
	else
		printf 'not ok %d - %s\n#   expected: [%s]\n#   actual:   [%s]\n' "$T_N" "$1" "$2" "$3"
		T_FAILED=$((T_FAILED + 1))
	fi
}

# finish: prints the tally and exits non-zero when any check failed.
finish() {
	if [ "$T_FAILED" -eq 0 ]; then
		printf 'all %d tests passed\n' "$T_N"
		exit 0
	fi
	printf '%d of %d tests failed\n' "$T_FAILED" "$T_N"
	exit 1
}
