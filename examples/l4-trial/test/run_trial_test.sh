#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Tests for run-trial.sh with docker, restic, refloat, curl and zstd
# replaced by the shims in fixtures/bin. Nothing real is started.
set -u
TRIAL_ROOT=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=test/helpers.sh
. "$TRIAL_ROOT/test/helpers.sh"
F=$TRIAL_ROOT/test/fixtures
A=$F/apps
WORK=$(mktemp -d) || exit 1
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/fixtures"
PATH=$F/bin:$PATH
export PATH

# trial ARGS...: one isolated run-trial.sh invocation (fresh data, out
# dir and log); prints its stdout and stderr.
trial() {
	rm -rf "$WORK/data" "$WORK/out"
	: >"$WORK/log"
	TRIAL_DATA=$WORK/data OUT=$WORK/out APPS_DIR=$A FAKE_LOG=$WORK/log \
		FAKE_FIXTURES=$WORK/fixtures TRIAL_ALLOW_NONROOT=1 REFLOAT=refloat RESTIC=restic \
		sh "$TRIAL_ROOT/run-trial.sh" "$@" 2>&1
}

# A full run of one app with one style: every command, in order.
cp "$F/rehearse-pass.json" "$WORK/fixtures/plain-live.json"
trial plain >/dev/null
D=$WORK/data
expected="restic version
refloat rehearse --help
docker compose -p trial-plain -f $A/plain/compose.yaml --env-file $A/plain/app.env down -v --remove-orphans
docker compose -p trial-plain -f $A/plain/compose.yaml --env-file $A/plain/app.env up -d --wait --wait-timeout 900
seed trial-plain $D/repos/plain-live
restic -r $D/repos/plain-live --password-file $D/restic-password init
backup live $D/repos/plain-live
refloat rehearse --project trial-plain --repo $D/repos/plain-live --password-file $D/restic-password --json --keep
docker compose -p trial-plain -f $A/plain/compose.yaml --env-file $A/plain/app.env down -v --remove-orphans
docker ps -aq --filter label=app.refloat.io/drill=true
docker volume ls -q --filter label=app.refloat.io/drill=true"
check "one app, one style: the command sequence" "$expected" "$(cat "$WORK/log")"
check "the rehearse JSON is kept" "" "$(cmp "$F/rehearse-pass.json" "$WORK/out/plain-live.json" 2>&1)"
check "the password file is private" "$D/restic-password" "$(find "$D/restic-password" -perm 0600)"

# Two apps, three runs: one row per run.
cp "$F/rehearse-pass.json" "$WORK/fixtures/demo-dump.json"
cp "$F/rehearse-fail.json" "$WORK/fixtures/demo-live.json"
cp "$F/rehearse-error.json" "$WORK/fixtures/plain-live.json"
out=$(trial demo plain)
expected="app,backup_style,verdict,failure_class,drill_ms,closure_blockers,closure_gaps,uncovered_mounts,auto_notes,hand_holding_notes
demo,dump,passed,,84213,0,3,1,,
demo,live,failed,start_failure,200512,1,2,0,,
plain,live,error,,0,,,0,error: no container on the source engine carries the label com.docker.compose.project=trial-plain (compose projects seen: none); the stack must be running (or at least created) there,"
check "results.csv rows" "$expected" "$(cat "$WORK/out/results.csv")"
check "the dump style maps the dump dir with --path" \
	"refloat rehearse --project trial-demo --repo $D/repos/demo-dump --password-file $D/restic-password --json --keep --path $D/demo/dumps" \
	"$(grep -- '--repo [^ ]*/demo-dump ' "$WORK/log")"
check "the live style passes no --path" \
	"refloat rehearse --project trial-demo --repo $D/repos/demo-live --password-file $D/restic-password --json --keep" \
	"$(grep -- '--repo [^ ]*/demo-live ' "$WORK/log")"
check "prepare.sh runs once per style" 2 "$(grep -c '^prepare trial-demo$' "$WORK/log")"
check "the summary follows the runs" \
	"TRIAL: INCOMPLETE (apps run: 2 of 10; harness errors: none) -> run the missing apps, fix the harness errors and rerun" \
	"$(printf '%s\n' "$out" | tail -n 1)"

# A seed failure is a harness error: no rehearsal, the run goes on.
cp "$F/rehearse-pass.json" "$WORK/fixtures/plain-live.json"
FAKE_SEED_FAIL=demo trial demo plain >/dev/null
expected="app,backup_style,verdict,failure_class,drill_ms,closure_blockers,closure_gaps,uncovered_mounts,auto_notes,hand_holding_notes
demo,dump,harness_error,,,,,,harness: seed.sh failed,
demo,live,harness_error,,,,,,harness: seed.sh failed,
plain,live,passed,,84213,0,3,1,,"
check "harness errors are recorded and the trial continues" "$expected" "$(cat "$WORK/out/results.csv")"
check "no rehearsal after a harness error" 0 "$(grep -c 'rehearse --project trial-demo' "$WORK/log")"

# No JSON at all: the row keeps the exit code and the first stderr line
# that is not progress.
rm -f "$WORK/fixtures/plain-live.json"
trial plain >/dev/null
check "a rehearsal without JSON" \
	"plain,live,error,,,,,,rehearse exit 2: fake refloat: no fixture $WORK/fixtures/plain-live.json," \
	"$(tail -n 1 "$WORK/out/results.csv")"

# A drill host is passed to rehearse and used for the leftover check.
cp "$F/rehearse-pass.json" "$WORK/fixtures/plain-live.json"
DRILL_HOST=tcp://newbox:2375 trial plain >/dev/null
check "the drill host reaches rehearse" 1 "$(grep -c -- '--drill-host tcp://newbox:2375$' "$WORK/log")"
check "leftovers are checked on the drill host" \
	"docker -H tcp://newbox:2375 ps -aq --filter label=app.refloat.io/drill=true" \
	"$(grep -- ' ps -aq ' "$WORK/log")"

# DRY_RUN prints the plan and touches nothing.
out=$(DRY_RUN=1 TRIAL_DATA=/srv/rf-trial OUT=/tmp/rf-out APPS_DIR=$A REFLOAT=refloat sh "$TRIAL_ROOT/run-trial.sh" plain 2>&1)
expected="== plain live
reset: docker compose -p trial-plain down -v --remove-orphans; rm -rf /srv/rf-trial/plain /srv/rf-trial/repos/plain-live
up: docker compose -p trial-plain up -d --wait --wait-timeout 900
seed: sh $A/plain/seed.sh
backup: restic init /srv/rf-trial/repos/plain-live; sh $A/plain/backup.sh live
rehearse: refloat rehearse --project trial-plain --repo /srv/rf-trial/repos/plain-live --password-file /srv/rf-trial/restic-password --json --keep > /tmp/rf-out/plain-live.json
teardown: docker compose -p trial-plain down -v --remove-orphans"
check "dry run prints the plan" "$expected" "$out"

# Refusals: each must stop before any docker command and delete nothing.
# refused NAME MESSAGE [VAR=VALUE...] COMMAND...
refused() {
	_name=$1
	_want=$2
	shift 2
	mkdir -p "$WORK/keep/repos/plain-live" "$WORK/keep/plain"
	: >"$WORK/keep/repos/plain-live/f"
	: >"$WORK/keep/plain/f"
	: >"$WORK/log"
	_got=$(env OUT="$WORK/out" FAKE_LOG="$WORK/log" FAKE_FIXTURES="$WORK/fixtures" APPS_DIR="$A" \
		TRIAL_ALLOW_NONROOT=1 REFLOAT=refloat RESTIC=restic "$@" 2>&1 | sed -n 's/^[0-9:]* ERROR: //p' | head -n 1)
	check "$_name" "$_want" "$_got"
	check "$_name: no docker command" 0 "$(grep -c '^docker compose' "$WORK/log")"
	check "$_name: nothing deleted" 2 "$(find "$WORK/keep" -name f | wc -l | tr -d ' ')"
}
refused "a data dir without the marker" \
	"$WORK/keep is not empty and has no .rf-trial-root marker: refusing to delete anything in it" \
	TRIAL_DATA="$WORK/keep" sh "$TRIAL_ROOT/run-trial.sh" plain
mkdir -p "$WORK/keep"
: >"$WORK/keep/.rf-trial-root"
refused "a data dir that climbs" \
	"TRIAL_DATA must be an absolute path at least two levels deep, made of letters, digits, dots, dashes and underscores (got '$WORK/keep/../keep')" \
	TRIAL_DATA="$WORK/keep/../keep" sh "$TRIAL_ROOT/run-trial.sh" plain
refused "an empty app argument" "invalid app name: ''" \
	TRIAL_DATA="$WORK/keep" sh "$TRIAL_ROOT/run-trial.sh" ""
refused "an app argument that is a path" "invalid app name: '../apps/plain'" \
	TRIAL_DATA="$WORK/keep" sh "$TRIAL_ROOT/run-trial.sh" ../apps/plain
refused "an unclear DRY_RUN" "DRY_RUN must be 0 or 1 (got 'yes')" \
	DRY_RUN=yes TRIAL_DATA="$WORK/keep" sh "$TRIAL_ROOT/run-trial.sh" plain
mkdir -p "$WORK/apps/plain"
printf 'STYLES=live/../../plain\n' >"$WORK/apps/plain/app.env"
refused "a style that is a path" "unknown backup style: live/../../plain" \
	APPS_DIR="$WORK/apps" TRIAL_DATA="$WORK/keep" sh "$TRIAL_ROOT/run-trial.sh" plain

# A run that stops early leaves a row, so an older pass cannot stand for it.
printf 'STYLES=nope\n' >"$WORK/apps/plain/app.env"
rm -rf "$WORK/data" "$WORK/out"
mkdir -p "$WORK/out"
printf '%s\n' "app,backup_style,verdict,failure_class,drill_ms,closure_blockers,closure_gaps,uncovered_mounts,auto_notes,hand_holding_notes" \
	"plain,nope,passed,,1,0,0,0,," >"$WORK/out/results.csv"
TRIAL_DATA=$WORK/data OUT=$WORK/out APPS_DIR=$WORK/apps FAKE_LOG=$WORK/log FAKE_FIXTURES=$WORK/fixtures \
	TRIAL_ALLOW_NONROOT=1 REFLOAT=refloat RESTIC=restic sh "$TRIAL_ROOT/run-trial.sh" plain >/dev/null 2>&1
check "a run that stops early records harness_error" \
	"plain,nope,harness_error,,,,,,harness: run stopped with status 1," "$(tail -n 1 "$WORK/out/results.csv")"

check "an unknown app is refused" 1 "$(trial nope >/dev/null; echo $?)"
check "the refusal names the app" "unknown app: nope" \
	"$(trial nope | sed -n 's/.*ERROR: \(unknown app: nope\).*/\1/p')"
finish
