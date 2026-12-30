#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-paperless into $TRIAL_REPO.
#   dump: pg_dump (plain SQL) into $TRIAL_DATA/paperless/dumps, the host
#         cron way, then backs up the dumps dir and the data and media
#         volumes. The database and redis volumes stay out of the backup.
#   live: backs up the data, media and database volumes as-is, no dump.
# The consume and export dirs are empty in the trial and left out: the
# closure report should list them.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
dump)
	dumps=$(app_dump_dir)
	mkdir -p "$dumps"
	out=$dumps/paperless-$(stamp).sql
	dc exec -T db pg_dump -U paperless -d paperless >"$out.tmp"
	mv "$out.tmp" "$out"
	restic_backup "$dumps" "$(volume_path data)" "$(volume_path media)"
	;;
live)
	restic_backup "$(volume_path data)" "$(volume_path media)" "$(volume_path pgdata)"
	;;
*)
	die "usage: backup.sh dump|live"
	;;
esac
