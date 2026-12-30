#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# prepare.sh: writes the Caddyfile Caddy needs before its first start: a
# static site plus the kind of reverse-proxy route homelabs keep only in
# this file.
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"

mkdir -p "$APP_DATA/conf" "$APP_DATA/site"
cat >"$APP_DATA/conf/Caddyfile" <<'CADDY'
:80 {
	handle_path /grafana/* {
		reverse_proxy grafana:3000
	}
	handle {
		root * /srv
		file_server
	}
}
CADDY
