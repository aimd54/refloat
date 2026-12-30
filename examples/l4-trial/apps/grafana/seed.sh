#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: waits for the preinstalled plugin, then saves one dashboard
# through Grafana's HTTP API
# (https://grafana.com/docs/grafana/latest/developers/http_api/dashboard/).
# Idempotent: the dashboard has a fixed uid and is saved with overwrite.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT
auth=admin:$ADMIN_PASSWORD

wait_http "$base/api/health" 300
# The plugin installs in the background; wait so the backup holds it.
retry 300 curl -fsS -u "$auth" -o /dev/null "$base/api/plugins/grafana-clock-panel/settings"
jq -n '{dashboard: {uid: "refloat-trial", title: "Refloat trial", panels: []}, overwrite: true}' |
	curl -fsS -o /dev/null -u "$auth" -H 'Content-Type: application/json' -d @- "$base/api/dashboards/db"
curl -fsS -u "$auth" "$base/api/dashboards/uid/refloat-trial" | jq -e '.dashboard.title == "Refloat trial"' >/dev/null ||
	die "grafana: dashboard refloat-trial missing"
log "grafana: plugin grafana-clock-panel and dashboard refloat-trial present"
