#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# run-trial.sh: the ten-app L4 trial.
#
# For every app and each backup style its app.env lists: reset, start,
# wait healthy, seed, back up, run "refloat rehearse" unattended, tear
# down, and append one row to out/results.csv. Nothing is touched between
# "backup" and "rehearse": that is what "unattended" means.
#
# Usage, as root on a disposable Linux Docker host with internet access:
#   sudo env REFLOAT=$PWD/bin/refloat examples/l4-trial/run-trial.sh            # all apps
#   sudo env REFLOAT=$PWD/bin/refloat examples/l4-trial/run-trial.sh miniflux   # some apps
#   DRY_RUN=1 examples/l4-trial/run-trial.sh miniflux                           # print the plan
#
# Environment: TRIAL_DATA (default /srv/rf-trial), OUT (default
# examples/l4-trial/out), REFLOAT, RESTIC, DRILL_HOST, MAX_WALL_CLOCK,
# WAIT_TIMEOUT (seconds for "compose up --wait", default 900).
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")" && pwd)
export TRIAL_ROOT
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"

APPS_ALL="immich miniflux paperless nextcloud wordpress vaultwarden uptime-kuma jellyfin grafana caddy"
APPS_DIR=${APPS_DIR:-$TRIAL_ROOT/apps}
OUT=${OUT:-$TRIAL_ROOT/out}
WAIT_TIMEOUT=${WAIT_TIMEOUT:-900}
TRIAL_PW=$TRIAL_DATA/restic-password
export TRIAL_PW

# app_styles APP: the backup styles listed in apps/APP/app.env.
app_styles() {
	(
		app_load "$APPS_DIR/$1"
		printf '%s\n' "$STYLES"
	)
}

preflight() {
	need docker jq tar zstd curl
	if [ "$(id -u)" != 0 ] && [ "${TRIAL_ALLOW_NONROOT:-0}" != 1 ]; then
		die "run as root: backups read container-owned files under /var/lib/docker"
	fi
	if [ -d "$TRIAL_DATA" ] && [ ! -f "$TRIAL_DATA/.rf-trial-root" ] && [ -n "$(ls -A "$TRIAL_DATA")" ]; then
		die "$TRIAL_DATA is not empty and has no .rf-trial-root marker: refusing to delete anything in it"
	fi
	mkdir -p "$TRIAL_DATA/repos" "$OUT"
	touch "$TRIAL_DATA/.rf-trial-root"
	if [ ! -f "$TRIAL_PW" ]; then
		(
			umask 077
			printf 'rf-trial-repo-password\n' >"$TRIAL_PW"
		)
	fi
	RESTIC=$(find_restic)
	REFLOAT_RESTIC_BIN=$RESTIC
	export RESTIC REFLOAT_RESTIC_BIN
	"$RESTIC" version >/dev/null || die "restic does not run: $RESTIC"
	"${REFLOAT:-refloat}" rehearse --help 2>&1 | grep -q -- '--project' ||
		die "'${REFLOAT:-refloat} rehearse' is not available: run 'make build' and set REFLOAT=\$PWD/bin/refloat"
	if [ ! -f "$OUT/results.csv" ]; then csv_header >"$OUT/results.csv"; fi
}

# record FIELD...: appends one row to out/results.csv.
record() {
	csv_row "$@" >>"$OUT/results.csv"
	log "result: $*"
}

teardown() {
	dc down -v --remove-orphans >>"$run_dir/compose.log" 2>&1 ||
		log "docker compose down failed for $PROJECT (see $run_dir/compose.log)"
}

# harness_error MESSAGE: the harness failed before refloat ran. The row
# does not count as a result; fix the cause and rerun the app.
harness_error() {
	log "harness error in $APP ($style): $1 (logs in $run_dir)"
	record "$APP" "$style" harness_error "" "" "" "" "" "harness: $1" ""
	teardown
}

# drill_docker ARGS...: docker against the engine that ran the sandbox.
drill_docker() {
	if [ -n "${DRILL_HOST:-}" ]; then
		docker -H "$DRILL_HOST" "$@"
	else
		docker "$@"
	fi
}

dry_run_one() {
	printf '== %s %s\n' "$APP" "$style"
	printf 'reset: docker compose -p %s down -v --remove-orphans; rm -rf %s %s\n' "$PROJECT" "$APP_DATA" "$TRIAL_REPO"
	if [ -f "$APP_DIR/prepare.sh" ]; then printf 'prepare: sh %s\n' "$APP_DIR/prepare.sh"; fi
	printf 'up: docker compose -p %s up -d --wait --wait-timeout %s\n' "$PROJECT" "$WAIT_TIMEOUT"
	printf 'seed: sh %s\n' "$APP_DIR/seed.sh"
	printf 'backup: restic init %s; sh %s %s\n' "$TRIAL_REPO" "$APP_DIR/backup.sh" "$style"
	printf 'rehearse: %s > %s\n' "$(rehearse "$style")" "$json"
	printf 'teardown: docker compose -p %s down -v --remove-orphans\n' "$PROJECT"
}

# run_one APP STYLE: one unattended rehearsal; records a row unless it
# stops early, in which case main records one.
run_one() {
	app_load "$APPS_DIR/$1"
	style=$2
	case "$style" in
	dump | live) ;;
	*) die "unknown backup style: $style" ;;
	esac
	TRIAL_REPO=$TRIAL_DATA/repos/$APP-$style
	export TRIAL_REPO
	run_dir=$OUT/$APP-$style
	json=$OUT/$APP-$style.json
	if [ "${DRY_RUN:-0}" = 1 ]; then
		dry_run_one
		return 0
	fi

	log "== $APP ($style): reset"
	rm -rf "$run_dir" "$json"
	mkdir -p "$run_dir/tmp"
	teardown
	wipe "$APP_DATA"
	wipe "$TRIAL_REPO"
	mkdir -p "$APP_DATA"
	if [ -f "$APP_DIR/prepare.sh" ]; then
		sh "$APP_DIR/prepare.sh" >"$run_dir/prepare.log" 2>&1 || {
			harness_error "prepare.sh failed"
			return 0
		}
	fi
	log "== $APP ($style): up"
	dc up -d --wait --wait-timeout "$WAIT_TIMEOUT" >>"$run_dir/compose.log" 2>&1 || {
		harness_error "docker compose up failed"
		return 0
	}
	log "== $APP ($style): seed"
	sh "$APP_DIR/seed.sh" >"$run_dir/seed.log" 2>&1 || {
		harness_error "seed.sh failed"
		return 0
	}
	log "== $APP ($style): backup"
	"$(find_restic)" -r "$TRIAL_REPO" --password-file "$TRIAL_PW" init >"$run_dir/backup.log" 2>&1 || {
		harness_error "restic init failed"
		return 0
	}
	sh "$APP_DIR/backup.sh" "$style" >>"$run_dir/backup.log" 2>&1 || {
		harness_error "backup.sh failed"
		return 0
	}

	log "== $APP ($style): rehearse"
	rc=0
	(
		TMPDIR=$run_dir/tmp
		export TMPDIR
		rehearse "$style"
	) >"$json" 2>"$run_dir/rehearse.log" || rc=$?
	verdict=$(json_verdict "$rc" "$json")
	failure=$(json_get "$json" '.failure_class // ""')
	drill_ms=$(json_get "$json" '.drill_ms // "" | tostring')
	blockers=$(json_closure_count "$json" blocker closure_blockers)
	gaps=$(json_closure_count "$json" gap closure_gaps)
	uncovered=$(json_uncovered "$json")
	notes=""
	err=$(json_get "$json" '.error // ""')
	if [ -n "$err" ]; then notes="error: $err"; fi
	if [ "$verdict" = unknown ] || { [ "$verdict" = error ] && [ -z "$err" ]; }; then
		# The first stderr line that is not slog progress: the flag error,
		# or the first line of a crash.
		notes="rehearse exit $rc: $(grep -v '^time=' "$run_dir/rehearse.log" 2>/dev/null | head -n 1)"
	fi
	bundle=$(json_get "$json" '.evidence // ""')
	if [ -n "$bundle" ] && [ -f "$bundle" ]; then
		extract_bundle "$bundle" "$run_dir/evidence" || log "could not unpack $bundle"
	fi
	notes=$(join_notes "$notes" "$(auto_flags "$run_dir/evidence")")

	log "== $APP ($style): teardown"
	teardown
	left=$(drill_docker ps -aq --filter label=app.refloat.io/drill=true 2>/dev/null | wc -l | tr -d ' ')
	if [ "$left" != 0 ]; then notes=$(join_notes "$notes" "auto:drill-containers-left=$left"); fi
	left=$(drill_docker volume ls -q --filter label=app.refloat.io/drill=true 2>/dev/null | wc -l | tr -d ' ')
	if [ "$left" != 0 ]; then notes=$(join_notes "$notes" "auto:drill-volumes-left=$left"); fi

	record "$APP" "$style" "$verdict" "$failure" "$drill_ms" "$blockers" "$gaps" "$uncovered" "$notes" ""
}

main() {
	case "${DRY_RUN:-0}" in
	0 | 1) ;;
	*) die "DRY_RUN must be 0 or 1 (got '$DRY_RUN')" ;;
	esac
	check_trial_data
	# An empty argument is a caller's unset variable, not "all apps".
	for app in "$@"; do
		case "$app" in
		"" | -* | *[!a-z0-9-]*) die "invalid app name: '$app'" ;;
		esac
	done
	apps=${*:-$APPS_ALL}
	for app in $apps; do
		[ -f "$APPS_DIR/$app/app.env" ] || die "unknown app: $app (known: $APPS_ALL)"
	done
	if [ "${DRY_RUN:-0}" != 1 ]; then preflight; fi
	for app in $apps; do
		for style in $(app_styles "$app"); do
			# A subshell per run: app.env variables never leak into the
			# next app, and a crash stops one run, not the trial.
			set +e
			(
				set -e
				run_one "$app" "$style"
			)
			rc=$?
			set -e
			if [ "$rc" != 0 ]; then
				log "run of $app ($style) stopped with status $rc (logs in $OUT/$app-$style)"
				# The latest row wins, so an older pass must not stand.
				if [ "${DRY_RUN:-0}" != 1 ]; then
					record "$app" "$style" harness_error "" "" "" "" "" "harness: run stopped with status $rc" ""
				fi
			fi
		done
	done
	if [ "${DRY_RUN:-0}" != 1 ]; then sh "$TRIAL_ROOT/summarize.sh" "$OUT/results.csv"; fi
}

main "$@"
