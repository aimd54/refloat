#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-immich into $TRIAL_REPO.
#   dump: runs Immich's own database backup job, which writes a gzipped
#         pg_dumpall into library/backups, then backs up the library
#         only. The postgres dir stays out of the backup.
#   live: backs up the library (without backups/) and the running
#         postgres dir as-is, with no dump.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
api=http://127.0.0.1:$TRIAL_PORT/api
library=$APP_DATA/library

# has_dump: a finished backup (Immich writes *.sql.gz.tmp, then renames).
has_dump() {
	for f in "$library"/backups/*.sql.gz; do
		[ -s "$f" ] && return 0
	done
	return 1
}

case "${1:-}" in
dump)
	token=$(jq -n --arg e "$ADMIN_EMAIL" --arg p "$ADMIN_PASSWORD" '{email: $e, password: $p}' |
		curl -fsS -H 'Content-Type: application/json' -d @- "$api/auth/login" | jq -r .accessToken)
	curl -fsS -o /dev/null -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
		-d '{"name":"backup-database"}' "$api/jobs"
	retry 300 has_dump
	restic_backup "$library"
	;;
live)
	restic_backup --exclude "$library/backups" "$library" "$APP_DATA/postgres"
	;;
*)
	die "usage: backup.sh dump|live"
	;;
esac
