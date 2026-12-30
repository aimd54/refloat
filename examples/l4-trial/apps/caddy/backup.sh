#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-caddy into $TRIAL_REPO.
#   live: backs up the site dir and the data and config volumes as-is,
#         but NOT the conf dir with the Caddyfile: the common mistake of
#         backing up volumes while the proxy config lives next to the
#         compose file. The closure report should name /etc/caddy as
#         unbacked.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
live)
	restic_backup "$APP_DATA/site" "$(volume_path caddy_data)" "$(volume_path caddy_config)"
	;;
*)
	die "usage: backup.sh live"
	;;
esac
