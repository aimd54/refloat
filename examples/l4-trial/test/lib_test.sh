#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Unit tests for lib.sh.
set -u
TRIAL_ROOT=$(cd "$(dirname "$0")/.." && pwd)
export TRIAL_ROOT
# shellcheck source=test/helpers.sh
. "$TRIAL_ROOT/test/helpers.sh"
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
F=$TRIAL_ROOT/test/fixtures
WORK=$(mktemp -d) || exit 1
trap 'rm -rf "$WORK"' EXIT

check "verdict of a passed run" passed "$(json_verdict 0 "$F/rehearse-pass.json")"
check "verdict of a failed run" failed "$(json_verdict 1 "$F/rehearse-fail.json")"
check "verdict of a setup error" error "$(json_verdict 2 "$F/rehearse-error.json")"
check "no JSON and exit 2 is a setup error" error "$(json_verdict 2 "$F/does-not-exist.json")"
check "no JSON and exit 1 is unknown" unknown "$(json_verdict 1 "$F/does-not-exist.json")"
check "failure class of a failed run" start_failure "$(json_get "$F/rehearse-fail.json" '.failure_class // ""')"
check "no failure class on a pass" "" "$(json_get "$F/rehearse-pass.json" '.failure_class // ""')"
check "drill time" 84213 "$(json_get "$F/rehearse-pass.json" '.drill_ms // "" | tostring')"
check "drill time of a missing file is empty" "" "$(json_get "$F/does-not-exist.json" '.drill_ms // "" | tostring')"
check "setup error message" \
	"no container on the source engine carries the label com.docker.compose.project=trial-plain (compose projects seen: none); the stack must be running (or at least created) there" \
	"$(json_get "$F/rehearse-error.json" '.error // ""')"
check "evidence bundle" /tmp/rf/evidence/run1.tar.zst "$(json_get "$F/rehearse-pass.json" '.evidence // ""')"
check "uncovered mounts" 1 "$(json_uncovered "$F/rehearse-pass.json")"
check "no mounts, none uncovered" 0 "$(json_uncovered "$F/rehearse-error.json")"
check "blockers from metrics" 0 "$(json_closure_count "$F/rehearse-pass.json" blocker closure_blockers)"
check "gaps from metrics" 3 "$(json_closure_count "$F/rehearse-pass.json" gap closure_gaps)"
check "metrics win over a null closure" 1 "$(json_closure_count "$F/rehearse-fail.json" blocker closure_blockers)"
check "blockers counted in the closure report" 1 "$(json_closure_count "$F/rehearse-closure-only.json" blocker closure_blockers)"
check "gaps counted in the closure report" 2 "$(json_closure_count "$F/rehearse-closure-only.json" gap closure_gaps)"
check "no closure, no count" "" "$(json_closure_count "$F/rehearse-error.json" blocker closure_blockers)"

check "dump not applied" auto:dump-not-applied "$(auto_flags "$F/evidence-dump")"
check "auth failure and egress" "auto:pg-auth-failed; auto:egress-at-boot" "$(auto_flags "$F/evidence-auth")"
check "missing role in a JSON transcript" auto:pg-role-missing "$(auto_flags "$F/evidence-role")"
check "a skipped pg_amcheck" auto:amcheck-skipped "$(auto_flags "$F/evidence-amcheck-skipped")"
check "corruption found by pg_amcheck" auto:amcheck-corruption "$(auto_flags "$F/evidence-amcheck")"
check "clean evidence has no flags" "" "$(auto_flags "$F/evidence-clean")"
check "missing evidence has no flags" "" "$(auto_flags "$F/no-such-dir")"
check "flags from two directories" "auto:dump-not-applied; auto:pg-role-missing" \
	"$(auto_flags "$F/evidence-dump" "$F/evidence-role")"

check "join two notes" "a; b" "$(join_notes a b)"
check "join skips an empty first note" b "$(join_notes "" b)"
check "join skips an empty second note" a "$(join_notes a "")"
check "join of nothing is empty" "" "$(join_notes "" "")"
check "retry returns once the command succeeds" ok "$(retry 3 true && echo ok)"
check "retry gives up after its limit" "ERROR: timeout after 0s: false" \
	"$( (retry 0 false) 2>&1 | sed 's/^[0-9:]* //')"
check "trial_png writes a PNG" 89504e47 \
	"$(trial_png "$WORK/seed/trial.png" && od -An -tx1 -N4 "$WORK/seed/trial.png" | tr -d ' \n')"
check "csv row sanitizes commas and newlines" "a,b;c,,d e" "$(csv_row a "b,c" "" "d
e")"

TRIAL_DATA=/srv/rf-trial
export TRIAL_DATA
app_load "$F/apps/demo"
check "app name" demo "$APP"
check "compose project" trial-demo "$PROJECT"
check "app data dir" /srv/rf-trial/demo "$APP_DATA"
check "styles from app.env" "dump live" "$STYLES"
check "dump dir from app.env" dumps "$DUMP_DIR"

# app.env cannot move the app outside its own data directory and project.
mkdir -p "$WORK/apps/moved" "$WORK/apps/repos"
printf 'STYLES=live\nPROJECT=other\nAPP=other\nAPP_DATA=/elsewhere\nTRIAL_DATA=/elsewhere\n' >"$WORK/apps/moved/app.env"
printf 'STYLES=live\n' >"$WORK/apps/repos/app.env"
check "app.env cannot redirect the project or the data dir" "moved trial-moved /srv/rf-trial/moved /srv/rf-trial" \
	"$(app_load "$WORK/apps/moved" && printf '%s %s %s %s' "$APP" "$PROJECT" "$APP_DATA" "$TRIAL_DATA")"
check "an app may not take the name of the repository dir" "ERROR: invalid app name: repos" \
	"$( (app_load "$WORK/apps/repos") 2>&1 | sed 's/^[0-9:]* //')"

# data_dir VALUE: whether check_trial_data accepts it.
data_dir() { (TRIAL_DATA=$1 && check_trial_data) >/dev/null 2>&1 && echo ok || echo refused; }
check "a data dir two levels deep is accepted" ok "$(data_dir /srv/rf-trial)"
for bad in "" / /srv /srv/ // //srv /srv/.. /srv/rf/../.. /srv/./rf srv/rf-trial "/srv/rf trial" '/srv/*'; do
	check "data dir '$bad' is refused" refused "$(data_dir "$bad")"
done

# wiped DATA PATH: whether wipe deletes PATH under DATA.
wiped() {
	(TRIAL_DATA=$1 && wipe "$2") >/dev/null 2>&1
	if [ -e "$WORK/in/app/f" ]; then printf 'in kept, '; else printf 'in gone, '; fi
	if [ -e "$WORK/out/f" ]; then echo out kept; else echo out gone; fi
}
mkdir -p "$WORK/in/app" "$WORK/out"
: >"$WORK/in/app/f"
: >"$WORK/out/f"
check "wipe refuses an empty path" "in kept, out kept" "$(wiped "$WORK/in" "")"
check "wipe refuses the data dir itself" "in kept, out kept" "$(wiped "$WORK/in" "$WORK/in")"
check "wipe refuses the data dir with a slash" "in kept, out kept" "$(wiped "$WORK/in" "$WORK/in/")"
check "wipe refuses a path outside the data dir" "in kept, out kept" "$(wiped "$WORK/in" "$WORK/out")"
check "wipe refuses a path that climbs out" "in kept, out kept" "$(wiped "$WORK/in" "$WORK/in/../out")"
check "wipe refuses an empty data dir" "in kept, out kept" "$(wiped "" "$WORK/out")"
ln -s "$WORK/out" "$WORK/in/link"
check "wipe refuses a path below a link" "in kept, out kept" "$(wiped "$WORK/in" "$WORK/in/link/f")"
check "wipe deletes a path in the data dir" "in gone, out kept" "$(wiped "$WORK/in" "$WORK/in/app")"

# compose PROJECT_NAME: what dc passes to docker, or its refusal.
compose() { (docker() { echo "ran $*"; } && PROJECT=$1 && dc down -v) 2>&1 | sed 's/^[0-9:]* //'; }
check "dc acts on a trial project" "ran compose -p trial-demo -f $APP_DIR/compose.yaml --env-file $APP_DIR/app.env down -v" \
	"$(compose trial-demo)"
for bad in "" trial- immich; do
	check "dc refuses the project '$bad'" "ERROR: not a trial project: '$bad'" "$(compose "$bad")"
done

DRY_RUN=1
REFLOAT=refloat
TRIAL_REPO=/r
TRIAL_PW=/pw
export DRY_RUN REFLOAT TRIAL_REPO TRIAL_PW
check "rehearse command for a live backup" \
	"refloat rehearse --project trial-demo --repo /r --password-file /pw --json --keep" \
	"$(rehearse live)"
check "rehearse command for a dump backup maps the dump dir" \
	"refloat rehearse --project trial-demo --repo /r --password-file /pw --json --keep --path /srv/rf-trial/demo/dumps" \
	"$(rehearse dump)"
check "rehearse command with a drill host and a time budget" \
	"refloat rehearse --project trial-demo --repo /r --password-file /pw --json --keep --drill-host tcp://newbox:2375 --max-wall-clock 90m" \
	"$(DRILL_HOST=tcp://newbox:2375 MAX_WALL_CLOCK=90m rehearse live)"
finish
