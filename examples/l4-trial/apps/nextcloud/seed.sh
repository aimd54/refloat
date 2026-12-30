#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: one file in the admin's Nextcloud, uploaded over WebDAV
# (https://docs.nextcloud.com/server/latest/developer_manual/client_apis/WebDAV/).
# The first start installs Nextcloud from NEXTCLOUD_ADMIN_* in
# compose.yaml. Idempotent: a WebDAV PUT replaces the file.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT
auth=$ADMIN_USERNAME:$ADMIN_PASSWORD
file=$APP_DATA/seed/refloat-trial.txt
url=$base/remote.php/dav/files/$ADMIN_USERNAME/refloat-trial.txt

installed() { curl -fsS "$base/status.php" | jq -e '.installed == true' >/dev/null; }
upload() { curl -fsS -u "$auth" -T "$file" "$url"; }

mkdir -p "$(dirname "$file")"
printf 'Refloat trial file.\nIt must survive the restore drill.\n' >"$file"
retry 900 installed
# The entrypoint adds the trusted domains just after the install: retry.
retry 120 upload
curl -fsS -u "$auth" "$url" | grep -q 'Refloat trial file' || die "nextcloud: the file did not come back"
log "nextcloud: refloat-trial.txt stored"
