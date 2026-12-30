#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# summarize.sh [RESULTS_CSV]: which apps pass the trial, and whether
# enough of them do. The latest row of each app and backup style wins, so
# rerunning an app replaces its earlier result.
#
# A row counts as an unattended pass when verdict=passed, the closure
# report has zero blockers, the evidence shows none of the suspect
# signatures (the dump never reached the database, the app could not log
# in, pg_amcheck found corruption), and hand_holding_notes does not start
# with "manual:". An app passes when at least one of its styles does.
#
# Environment: PASS_MIN, the apps that must pass (default 5), and
# APPS_TOTAL, the apps in the trial (default 10).
set -eu
f=${1:-$(cd "$(dirname "$0")" && pwd)/out/results.csv}
if [ ! -f "$f" ]; then
	echo "no results file: $f" >&2
	exit 1
fi
awk -F, -v min="${PASS_MIN:-5}" -v total="${APPS_TOTAL:-10}" '
# Reading verdict[k] would create k, so every lookup tests "k in verdict" first.
function counts(k) {
	if (!(k in verdict)) return 0
	return verdict[k] == "passed" && blockers[k] == "0" &&
		auto[k] !~ /auto:(dump-not-applied|pg-auth-failed|pg-role-missing|mysql-auth-failed|amcheck-corruption)/ &&
		hand[k] !~ /^ *manual:/
}
function cell(k) {
	if (!(k in verdict)) return "-"
	if (verdict[k] == "passed" && !counts(k)) return "passed*"
	return verdict[k]
}
NR == 1 { next }
NF < 10 { next }
{
	if (!($1 in seen)) { seen[$1] = 1; apps[++n] = $1 }
	k = $1 SUBSEP $2
	verdict[k] = $3; blockers[k] = $6; auto[k] = $9; hand[k] = $10
}
END {
	# insertion sort keeps the table stable and alphabetical
	for (i = 2; i <= n; i++) {
		a = apps[i]
		for (j = i - 1; j > 0 && apps[j] > a; j--) apps[j + 1] = apps[j]
		apps[j + 1] = a
	}
	printf "%-12s %-14s %-14s %s\n", "app", "dump", "live", "pass"
	passing = 0; plist = ""; herr = 0; hlist = ""
	for (i = 1; i <= n; i++) {
		a = apps[i]
		ok = counts(a SUBSEP "dump") || counts(a SUBSEP "live")
		if (ok) { passing++; plist = plist " " a }
		if (cell(a SUBSEP "dump") == "harness_error" || cell(a SUBSEP "live") == "harness_error") {
			herr++; hlist = hlist " " a
		}
		printf "%-12s %-14s %-14s %s\n", a, cell(a SUBSEP "dump"), cell(a SUBSEP "live"), ok ? "yes" : "no"
	}
	print "passed* = the drill passed but does not count: closure blockers, suspect evidence or a \"manual:\" note"
	printf "apps run: %d of %d; passing: %d; harness errors: %d\n", n, total, passing, herr
	printf "passing apps:%s\n", (plist == "") ? " none" : plist
	if (n < total || herr > 0) {
		printf "TRIAL: INCOMPLETE (apps run: %d of %d; harness errors:%s) -> run the missing apps, fix the harness errors and rerun\n", n, total, (hlist == "") ? " none" : hlist
	} else if (passing >= min) {
		printf "TRIAL: PASS (%d of %d apps pass unattended; threshold %d)\n", passing, n, min
	} else {
		printf "TRIAL: FAIL (%d of %d apps pass unattended; threshold %d)\n", passing, n, min
	}
}' "$f"
