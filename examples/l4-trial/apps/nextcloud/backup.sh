#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-nextcloud into $TRIAL_REPO.
#   dump: pg_dump (plain SQL) into $TRIAL_DATA/nextcloud/dumps, the host
#         cron way, then backs up the dumps dir and the nextcloud volume
#         (config, apps and user files). The database volume stays out.
#   live: backs up the nextcloud and database volumes as-is, no dump.
# Nextcloud's backup guide recommends maintenance mode first; like many
# homelabs, the trial skips it.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
dump)
	dumps=$(app_dump_dir)
	mkdir -p "$dumps"
	out=$dumps/nextcloud-$(stamp).sql
	dc exec -T db pg_dump -U nextcloud -d nextcloud >"$out.tmp"
	mv "$out.tmp" "$out"
	restic_backup "$dumps" "$(volume_path nextcloud)"
	;;
live)
	restic_backup "$(volume_path nextcloud)" "$(volume_path db)"
	;;
*)
	die "usage: backup.sh dump|live"
	;;
esac
