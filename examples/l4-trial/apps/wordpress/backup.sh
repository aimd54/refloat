#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-wordpress into $TRIAL_REPO.
#   dump: mariadb-dump into $TRIAL_DATA/wordpress/dumps, the host cron
#         way, then backs up the dumps dir and the wordpress volume. The
#         database volume stays out. L4 loads
#         the dump into the stack's own MariaDB.
#   live: backs up the wordpress and database volumes as-is, no dump.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
dump)
	dumps=$(app_dump_dir)
	mkdir -p "$dumps"
	out=$dumps/wordpress-$(stamp).sql
	# shellcheck disable=SC2016 # expanded by the shell inside the container
	dc exec -T db sh -c 'exec mariadb-dump --single-transaction --no-tablespaces -u"$MARIADB_USER" -p"$MARIADB_PASSWORD" "$MARIADB_DATABASE"' >"$out.tmp"
	mv "$out.tmp" "$out"
	restic_backup "$dumps" "$(volume_path wordpress)"
	;;
live)
	restic_backup "$(volume_path wordpress)" "$(volume_path db)"
	;;
*)
	die "usage: backup.sh dump|live"
	;;
esac
