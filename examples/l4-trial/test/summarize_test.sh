#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Tests for summarize.sh against fixtures/results.csv.
set -u
TRIAL_ROOT=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=test/helpers.sh
. "$TRIAL_ROOT/test/helpers.sh"
F=$TRIAL_ROOT/test/fixtures
WORK=$(mktemp -d) || exit 1
trap 'rm -rf "$WORK"' EXIT

expected='app          dump           live           pass
caddy        -              harness_error  no
grafana      -              failed         no
immich       passed         passed         yes
jellyfin     -              passed         yes
miniflux     passed         failed         yes
nextcloud    passed*        passed*        no
paperless    passed         passed         yes
uptime-kuma  -              error          no
vaultwarden  -              passed         yes
wordpress    passed*        passed*        no
passed* = the drill passed but does not count: closure blockers, suspect evidence or a "manual:" note
apps run: 10 of 10; passing: 5; harness errors: 1
passing apps: immich jellyfin miniflux paperless vaultwarden
TRIAL: INCOMPLETE (apps run: 10 of 10; harness errors: caddy) -> run the missing apps, fix the harness errors and rerun'
check "summary of the fixture (latest row per app and style wins)" "$expected" "$(sh "$TRIAL_ROOT/summarize.sh" "$F/results.csv")"

sed 's/^caddy,live,harness_error,.*/caddy,live,passed,,30000,0,1,1,,/' "$F/results.csv" >"$WORK/rerun.csv"
check "six passes meet the default threshold" \
	"TRIAL: PASS (6 of 10 apps pass unattended; threshold 5)" \
	"$(sh "$TRIAL_ROOT/summarize.sh" "$WORK/rerun.csv" | tail -n 1)"
check "a higher threshold fails the trial" \
	"TRIAL: FAIL (6 of 10 apps pass unattended; threshold 7)" \
	"$(PASS_MIN=7 sh "$TRIAL_ROOT/summarize.sh" "$WORK/rerun.csv" | tail -n 1)"
check "fewer apps than planned is incomplete" \
	"TRIAL: INCOMPLETE (apps run: 10 of 11; harness errors: none) -> run the missing apps, fix the harness errors and rerun" \
	"$(APPS_TOTAL=11 sh "$TRIAL_ROOT/summarize.sh" "$WORK/rerun.csv" | tail -n 1)"

head -n 1 "$F/results.csv" >"$WORK/empty.csv"
check "no rows yet" \
	"passing apps: none
TRIAL: INCOMPLETE (apps run: 0 of 10; harness errors: none) -> run the missing apps, fix the harness errors and rerun" \
	"$(sh "$TRIAL_ROOT/summarize.sh" "$WORK/empty.csv" | tail -n 2)"
check "a missing results file is an error" "no results file: $WORK/nope.csv
(exit 1)" "$(sh "$TRIAL_ROOT/summarize.sh" "$WORK/nope.csv" 2>&1; echo "(exit $?)")"
finish
