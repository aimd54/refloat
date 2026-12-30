#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: one admin user and one uploaded photo in Immich, through its
# REST API (https://api.immich.app). Idempotent: an existing admin is
# reused, and Immich answers a re-upload of the same file "duplicate".
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
api=http://127.0.0.1:$TRIAL_PORT/api

wait_http "$api/server/ping" 600
if [ "$(curl -fsS "$api/server/config" | jq -r .isInitialized)" != true ]; then
	jq -n --arg e "$ADMIN_EMAIL" --arg p "$ADMIN_PASSWORD" '{email: $e, password: $p, name: "Trial Admin"}' |
		curl -fsS -H 'Content-Type: application/json' -d @- "$api/auth/admin-sign-up" >/dev/null
fi
token=$(jq -n --arg e "$ADMIN_EMAIL" --arg p "$ADMIN_PASSWORD" '{email: $e, password: $p}' |
	curl -fsS -H 'Content-Type: application/json' -d @- "$api/auth/login" | jq -r .accessToken)

photo=$APP_DATA/seed/refloat-trial.png
trial_png "$photo"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
status=$(curl -fsS -H "Authorization: Bearer $token" \
	-F "assetData=@$photo" -F "fileCreatedAt=$now" -F "fileModifiedAt=$now" \
	"$api/assets" | jq -r .status)
case "$status" in
created | duplicate) log "immich: photo upload $status" ;;
*) die "immich: unexpected upload status '$status'" ;;
esac
