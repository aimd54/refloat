#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: publishes one page and reloads Caddy with its CLI
# ("caddy reload", as the image documentation shows). Idempotent: the
# page is rewritten and the reload is graceful.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT

printf '<!doctype html><title>refloat-trial</title><p>Served by Caddy for the Refloat L4 trial.</p>\n' \
	>"$APP_DATA/site/index.html"
wait_http "$base/" 120
dc exec -T -w /etc/caddy caddy caddy reload
curl -fsS "$base/" | grep -q 'refloat-trial' || die "caddy: the page is not served"
log "caddy: page served"
