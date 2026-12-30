#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-jellyfin into $TRIAL_REPO.
#   live: backs up the config dir (users, libraries, metadata database)
#         and the media dir as-is. The cache dir is left out, as most
#         homelabs do: the closure report should list it.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
live)
	restic_backup "$APP_DATA/config" "$APP_DATA/media"
	;;
*)
	die "usage: backup.sh live"
	;;
esac
