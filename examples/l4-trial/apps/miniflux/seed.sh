#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: one category and one feed with its entries in Miniflux, through
# its REST API (https://miniflux.app/docs/api.html). The admin user comes
# from CREATE_ADMIN in compose.yaml. Idempotent: existing items are reused.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT
auth=$ADMIN_USERNAME:$ADMIN_PASSWORD
feed_url=https://github.com/miniflux/v2/releases.atom

wait_http "$base/healthcheck" 300
category=$(curl -fsS -u "$auth" "$base/v1/categories" | jq -r '.[] | select(.title == "Trial") | .id')
if [ -z "$category" ]; then
	category=$(curl -fsS -u "$auth" -H 'Content-Type: application/json' \
		-d '{"title":"Trial"}' "$base/v1/categories" | jq -r .id)
fi
feed=$(curl -fsS -u "$auth" "$base/v1/feeds" | jq -r --arg u "$feed_url" '.[] | select(.feed_url == $u) | .id')
if [ -z "$feed" ]; then
	# Miniflux fetches the feed while creating it, so entries exist at once.
	jq -n --arg u "$feed_url" --argjson c "$category" '{feed_url: $u, category_id: $c}' |
		curl -fsS -u "$auth" -H 'Content-Type: application/json' -d @- "$base/v1/feeds" >/dev/null
fi
total=$(curl -fsS -u "$auth" "$base/v1/entries?limit=1" | jq -r .total)
[ "$total" -gt 0 ] || die "miniflux: the feed has no entries"
log "miniflux: $total entries"
