#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: one invited user in Vaultwarden, through the admin API (log in
# with ADMIN_TOKEN, then POST /admin/invite). Without SMTP the invitation
# is stored in the database, so the user row is real data. Idempotent:
# the invite is sent only when /admin/users/by-mail does not know the user.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT
jar=$APP_DATA/seed/admin-cookies

wait_http "$base/alive" 300
mkdir -p "$(dirname "$jar")"
curl -fsS -o /dev/null -c "$jar" --data-urlencode "token=$ADMIN_TOKEN" "$base/admin"
code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" "$base/admin/users/by-mail/$USER_EMAIL")
case "$code" in
200) ;;
404)
	jq -n --arg e "$USER_EMAIL" '{email: $e}' |
		curl -fsS -o /dev/null -b "$jar" -H 'Content-Type: application/json' -d @- "$base/admin/invite"
	;;
*) die "vaultwarden: HTTP $code from /admin/users/by-mail" ;;
esac
[ "$(curl -fsS -b "$jar" "$base/admin/users/by-mail/$USER_EMAIL" | jq -r .email)" = "$USER_EMAIL" ] ||
	die "vaultwarden: user $USER_EMAIL missing after the invite"
log "vaultwarden: user $USER_EMAIL present"
