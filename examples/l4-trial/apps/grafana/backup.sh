#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# backup.sh STYLE: backs up trial-grafana into $TRIAL_REPO.
#   live: backs up the running grafana-storage volume (SQLite database
#         and plugins) as-is.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

case "${1:-}" in
live)
	restic_backup "$(volume_path grafana-storage)"
	;;
*)
	die "usage: backup.sh live"
	;;
esac
