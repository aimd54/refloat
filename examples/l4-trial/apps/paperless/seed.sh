#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: one consumed document in Paperless-ngx, through its REST API
# (https://docs.paperless-ngx.com/api/). The admin user comes from
# PAPERLESS_ADMIN_* in compose.yaml. Idempotent: a document titled
# refloat-trial is uploaded only when none exists.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
api=http://127.0.0.1:$TRIAL_PORT/api
auth=$ADMIN_USERNAME:$ADMIN_PASSWORD

count() { curl -fsS -u "$auth" "$api/documents/?title__iexact=refloat-trial" | jq -r .count; }
stored() { [ "$(count)" = 1 ]; }

# The container creates the admin during start-up; wait until it logs in.
retry 600 curl -fsS -u "$auth" -o /dev/null "$api/documents/"
if [ "$(count)" = 0 ]; then
	doc=$APP_DATA/seed/refloat-trial.txt
	mkdir -p "$(dirname "$doc")"
	printf 'Refloat trial document.\nIt must survive the restore drill.\n' >"$doc"
	curl -fsS -u "$auth" -F "document=@$doc" -F title=refloat-trial \
		"$api/documents/post_document/" >/dev/null
fi
retry 300 stored
log "paperless: document refloat-trial stored"
