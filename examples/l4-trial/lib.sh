# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# shellcheck shell=sh
# lib.sh: helpers shared by run-trial.sh and every apps/<app>/prepare.sh,
# seed.sh and backup.sh. Source it, do not execute it. Callers set
# TRIAL_ROOT (the examples/l4-trial directory) first.
#
# Environment (run-trial.sh sets and exports all of these):
#   TRIAL_DATA      root of all trial data (default /srv/rf-trial)
#   TRIAL_REPO      restic repository of the current app and backup style
#   TRIAL_PW        password file of TRIAL_REPO
#   RESTIC          restic binary (default: restic on PATH, else the
#                   repository's .tools/restic from "make tools")
#   REFLOAT         refloat binary (default: refloat on PATH)
#   DRILL_HOST      Docker host for the sandbox (rehearse --drill-host)
#   MAX_WALL_CLOCK  drill budget (rehearse --max-wall-clock), e.g. 90m
#   DRY_RUN=1       print the rehearse command instead of running it

TRIAL_DATA=${TRIAL_DATA:-/srv/rf-trial}
export TRIAL_DATA

log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }

die() {
	log "ERROR: $*"
	exit 1
}

# need CMD...: exits unless every command is on PATH.
need() {
	for _need in "$@"; do
		command -v "$_need" >/dev/null 2>&1 || die "missing command: $_need"
	done
}

# stamp: a UTC timestamp for file names, e.g. 20261004T101500Z.
stamp() { date -u +%Y%m%dT%H%M%SZ; }

# find_restic: prints the restic binary to use.
find_restic() {
	if [ -n "${RESTIC:-}" ]; then
		printf '%s\n' "$RESTIC"
	elif command -v restic >/dev/null 2>&1; then
		command -v restic
	elif [ -x "$TRIAL_ROOT/../../.tools/restic" ]; then
		printf '%s/restic\n' "$(cd "$TRIAL_ROOT/../../.tools" && pwd)"
	else
		die "restic not found: run 'make tools' at the repository root or install restic"
	fi
}

# check_trial_data: exits unless TRIAL_DATA is a plain absolute path at
# least two levels deep.
check_trial_data() {
	case "${TRIAL_DATA:-}/" in
	*[!A-Za-z0-9._/-]* | *//* | */./* | */../*) ;;
	/*/*/*) return 0 ;;
	esac
	die "TRIAL_DATA must be an absolute path at least two levels deep, made of letters, digits, dots, dashes and underscores (got '${TRIAL_DATA:-}')"
}

# wipe PATH: deletes PATH, which must lie below TRIAL_DATA both as
# written and once links are resolved.
wipe() {
	check_trial_data
	case "$1/" in
	*//* | */./* | */../*) die "refusing to delete '$1'" ;;
	"$TRIAL_DATA"/?*) ;;
	*) die "refusing to delete '$1': it is not below $TRIAL_DATA" ;;
	esac
	_parent=$(dirname "$1")
	[ -d "$_parent" ] || return 0
	_root=$(cd "$TRIAL_DATA" && pwd -P)
	_parent=$(cd "$_parent" && pwd -P)
	case "$_parent/" in
	"${_root:?}"/*) rm -rf "$1" ;;
	*) die "refusing to delete '$1': a link leads out of $TRIAL_DATA" ;;
	esac
}

# app_load DIR: reads DIR/app.env and sets APP (the dir name), APP_DIR,
# APP_DATA ($TRIAL_DATA/<app>, the app's host data) and PROJECT (the
# compose project, trial-<app>), all exported and out of app.env's reach.
# app.env must set STYLES and may set DUMP_DIR (relative to APP_DATA) and
# anything compose.yaml interpolates.
app_load() {
	[ -f "$1/app.env" ] || die "no app.env in $1"
	_app_dir=$(cd "$1" && pwd)
	_data=$TRIAL_DATA
	STYLES=""
	DUMP_DIR=""
	# shellcheck source=/dev/null
	. "$_app_dir/app.env"
	TRIAL_DATA=$_data
	APP_DIR=$_app_dir
	APP=$(basename "$APP_DIR")
	case "$APP" in
	repos | -* | *[!a-z0-9-]*) die "invalid app name: $APP" ;;
	esac
	PROJECT=trial-$APP
	APP_DATA=$TRIAL_DATA/$APP
	[ -n "$STYLES" ] || die "$APP_DIR/app.env sets no STYLES"
	export APP APP_DIR APP_DATA PROJECT
}

# dc ARGS...: docker compose for the loaded app. An empty project name
# would make compose pick one from the environment or the directory.
dc() {
	case "${PROJECT:-}" in
	trial-?*) ;;
	*) die "not a trial project: '${PROJECT:-}'" ;;
	esac
	docker compose -p "$PROJECT" -f "$APP_DIR/compose.yaml" --env-file "$APP_DIR/app.env" "$@"
}

# volume_path NAME: host directory of the app's named volume NAME.
volume_path() {
	docker volume inspect -f '{{ .Mountpoint }}' "${PROJECT}_$1"
}

# app_dump_dir: the host directory backup.sh writes dumps into.
app_dump_dir() {
	[ -n "${DUMP_DIR:-}" ] || die "$APP_DIR/app.env sets no DUMP_DIR"
	printf '%s/%s\n' "$APP_DATA" "$DUMP_DIR"
}

# restic_backup PATH...: one snapshot of the given host paths in TRIAL_REPO.
restic_backup() {
	[ -n "${TRIAL_REPO:-}" ] || die "TRIAL_REPO is not set"
	[ -n "${TRIAL_PW:-}" ] || die "TRIAL_PW is not set"
	"$(find_restic)" -r "$TRIAL_REPO" --password-file "$TRIAL_PW" backup "$@"
}

# retry SECONDS CMD...: reruns CMD (a command or a function) every 3
# seconds until it succeeds; dies after SECONDS. CMD's output is dropped.
retry() {
	_limit=$1
	shift
	_waited=0
	until "$@" >/dev/null 2>&1; do
		[ "$_waited" -lt "$_limit" ] || die "timeout after ${_limit}s: $*"
		sleep 3
		_waited=$((_waited + 3))
	done
}

# wait_http URL SECONDS: polls until URL answers below HTTP 400.
wait_http() {
	retry "$2" curl -fsS -o /dev/null --max-time 5 "$1"
}

# trial_png FILE: writes a 16x16 PNG, the photo the seeds upload.
trial_png() {
	mkdir -p "$(dirname "$1")"
	printf '%s' 'iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAIAAACQkWg2AAABlklEQVR42hXR4RiFMQiG4Q9hCEMIYQghhDCEEIbwIIQQQgghDOHs9Lu7662+72N8zA/5WB/6YR/7wz/OBx/xkR/10R/34/sGYzAHMlgDHdhgD3xwBgxikIMa9OCOByZjMicyWROd2GRPfHImTGKSk5r05M4HhCFMQYQlqGDCFlw4AkIIKZTQwpUHFmMxF7JYC13YYi98cRYsYpGLWvTirgeUoUxFlKWoYspWXDkKSiiplNLK1QeMYUxDjGWoYcY23DgGRhhplNHGtQc2YzM3slkb3dhmb3xzNmxik5va9ObuB5zhTEec5ahjznbcOQ5OOOmU0871Bw7jMA9yWAc92GEf/HAOHOKQhzr04Z4H/s95534HfCd5S77YL8gb/Zr/FZBQ0HDf679gBDOQYAUaWLADD0782yPIoIIObjyQjGQmkqxEE0t24snJ//BIMqmkk5sPFKOYhRSr0MKKXXhx6h8liiyq6OLWA81oZiPNarSxZjfenP4Hjyabarq5/cBlXOZFLuuiF7vsi1/O/a8Zl7zUpS/38gNq4ZAQAX6pcwAAAABJRU5ErkJggg==' |
		base64 -d >"$1"
}

# rehearse STYLE: runs "refloat rehearse" for the loaded app. The dump
# style also maps the app's dump dir (--path), which no container mounts.
rehearse() {
	_style=$1
	set -- "${REFLOAT:-refloat}" rehearse --project "$PROJECT" --repo "$TRIAL_REPO" \
		--password-file "$TRIAL_PW" --json --keep
	if [ "$_style" = dump ] && [ -n "${DUMP_DIR:-}" ]; then
		set -- "$@" --path "$APP_DATA/$DUMP_DIR"
	fi
	if [ -n "${DRILL_HOST:-}" ]; then set -- "$@" --drill-host "$DRILL_HOST"; fi
	if [ -n "${MAX_WALL_CLOCK:-}" ]; then set -- "$@" --max-wall-clock "$MAX_WALL_CLOCK"; fi
	if [ "${DRY_RUN:-0}" = 1 ]; then
		printf '%s\n' "$*"
		return 0
	fi
	"$@"
}

# json_verdict EXIT_CODE FILE: passed | failed | error from rehearse's
# --json output. Without valid JSON: exit code 2 is "error" (nothing was
# rehearsed), anything else "unknown".
json_verdict() {
	if jq -e 'type == "object"' "$2" >/dev/null 2>&1; then
		jq -r '.verdict // "unknown"' "$2"
	elif [ "$1" = 2 ]; then
		printf 'error\n'
	else
		printf 'unknown\n'
	fi
}

# json_get FILE FILTER: jq -r FILTER, or nothing when FILE is not JSON.
json_get() {
	jq -r "$2" "$1" 2>/dev/null || true
}

# json_uncovered FILE: how many mounts no snapshot covers.
json_uncovered() {
	json_get "$1" '[.mounts[]? | select(.covered == false)] | length'
}

# json_closure_count FILE SEVERITY METRIC: closure findings of one
# severity: the run metric when present, else counted in the closure
# report, else nothing (the drill stopped before the report).
json_closure_count() {
	jq -r --arg sev "$2" --arg key "$3" '
		if .metrics[$key] != null then .metrics[$key]
		elif .closure == null then ""
		else [.closure.findings[]? | select(.severity == $sev)] | length
		end | tostring' "$1" 2>/dev/null || true
}

# extract_bundle BUNDLE DIR: unpacks a tar.zst evidence bundle.
extract_bundle() {
	mkdir -p "$2"
	zstd -dcq "$1" | tar -xf - -C "$2"
}

# auto_flags DIR...: scans unpacked evidence (transcript.jsonl and
# logs-*.txt) for known signatures; prints "auto:..." flags joined by
# "; ". Missing directories are skipped.
auto_flags() {
	_flags=""
	for _rule in \
		'dump not applied|auto:dump-not-applied' \
		'password authentication failed|auto:pg-auth-failed' \
		'role \\?"[^"\\]+\\?" does not exist|auto:pg-role-missing' \
		"Access denied for user '([^r]|r[^f]|rf[^_])|auto:mysql-auth-failed" \
		'pg_amcheck found corruption|auto:amcheck-corruption' \
		'consistency (not verified|check skipped)|auto:amcheck-skipped' \
		'Temporary failure (in name resolution|resolving)|Could not resolve host|no such host|EAI_AGAIN|ENOTFOUND|i/o timeout|auto:egress-at-boot' \
		'drills never pull by tag|auto:image-not-pinned' \
		'not a restorable directory|auto:file-mount-dropped' \
		'has no confirmed backup mapping|auto:unmapped-mount'; do
		_pattern=${_rule%|*}
		_flag=${_rule##*|}
		if grep -rqsE -e "$_pattern" "$@" 2>/dev/null; then
			_flags=$(join_notes "$_flags" "$_flag")
		fi
	done
	printf '%s\n' "$_flags"
}

# join_notes A B: "A; B", skipping empty parts.
join_notes() {
	if [ -n "$1" ] && [ -n "$2" ]; then
		printf '%s; %s\n' "$1" "$2"
	else
		printf '%s\n' "$1$2"
	fi
}

# csv_header: the first line of out/results.csv.
csv_header() {
	printf '%s\n' "app,backup_style,verdict,failure_class,drill_ms,closure_blockers,closure_gaps,uncovered_mounts,auto_notes,hand_holding_notes"
}

# csv_row FIELD...: one CSV line. Commas inside a field become ';' and
# newlines become spaces, so every column stays split-safe for awk.
csv_row() {
	_sep=""
	for _field in "$@"; do
		printf '%s%s' "$_sep" "$(printf '%s' "$_field" | tr ',\n\r' ';  ')"
		_sep=","
	done
	printf '\n'
}
