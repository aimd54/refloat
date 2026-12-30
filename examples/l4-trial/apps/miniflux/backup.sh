#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-miniflux into $TRIAL_REPO.
#   dump: pg_dump (plain SQL) into $TRIAL_DATA/miniflux/dumps, the host
#         cron way, then backs up the dumps dir only. run-trial.sh maps
#         it with "rehearse --path", since no container mounts it.
#   live: backs up the running database volume as-is, with no dump.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
dump)
	dumps=$(app_dump_dir)
	mkdir -p "$dumps"
	out=$dumps/miniflux-$(stamp).sql
	dc exec -T db pg_dump -U miniflux -d miniflux >"$out.tmp"
	mv "$out.tmp" "$out"
	restic_backup "$dumps"
	;;
live)
	restic_backup "$(volume_path miniflux-db)"
	;;
*)
	die "usage: backup.sh dump|live"
	;;
esac
